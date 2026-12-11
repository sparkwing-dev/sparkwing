package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
)

var allCommands = func() []*Command {
	var commands []*Command
	for _, surface := range clisurface.Registry() {
		if surface.Path != "sparkwing" && !strings.HasPrefix(surface.Path, "sparkwing ") {
			continue
		}
		command := surfaceHelp(surface)
		commands = append(commands, &command)
	}
	return commands
}()

type CommandIndexJSON struct {
	Path            string `json:"path"`
	Synopsis        string `json:"synopsis"`
	SubcommandCount int    `json:"subcommand_count"`

	Hidden bool `json:"hidden,omitempty"`
}

type CommandJSON struct {
	Path        string           `json:"path"`
	Synopsis    string           `json:"synopsis"`
	Description string           `json:"description,omitempty"`
	Details     string           `json:"details,omitempty"`
	Hidden      bool             `json:"hidden,omitempty"`
	Subcommands []SubcommandJSON `json:"subcommands,omitempty"`
	PosArgs     []PosArgJSON     `json:"positional_args,omitempty"`
	Flags       []FlagJSON       `json:"flags,omitempty"`
	Examples    []ExampleJSON    `json:"examples,omitempty"`
}

type SubcommandJSON struct {
	Name     string `json:"name"`
	Synopsis string `json:"synopsis"`
	Section  string `json:"section,omitempty"`
}

type PosArgJSON struct {
	Name     string `json:"name"`
	Desc     string `json:"description"`
	Required bool   `json:"required"`
}

type FlagJSON struct {
	Name          string   `json:"name"`
	Short         string   `json:"short,omitempty"`
	Argument      string   `json:"argument,omitempty"`
	Desc          string   `json:"description"`
	Group         string   `json:"group,omitempty"`
	Default       string   `json:"default,omitempty"`
	Required      bool     `json:"required,omitempty"`
	RequiredWhen  string   `json:"required_when,omitempty"`
	RequiresFlags []string `json:"requires_flags,omitempty"`
	ConflictsWith []string `json:"conflicts_with,omitempty"`
	Hidden        bool     `json:"hidden,omitempty"`
}

type ExampleJSON struct {
	Description string `json:"description"`
	Command     string `json:"command"`
}

func toCommandJSON(c *Command) CommandJSON {
	out := CommandJSON{
		Path:        c.Path,
		Synopsis:    c.Synopsis,
		Description: c.Description,
		Details:     c.Details,
		Hidden:      c.Hidden,
	}

	for _, s := range visibleSubcommands(*c) {
		out.Subcommands = append(out.Subcommands, SubcommandJSON(s))
	}
	for _, p := range c.PosArgs {
		out.PosArgs = append(out.PosArgs, PosArgJSON(p))
	}
	for _, f := range c.Flags {
		if f.Hidden {
			continue
		}
		out.Flags = append(out.Flags, FlagJSON{
			Name:          f.Name,
			Short:         f.Short,
			Argument:      f.Argument,
			Desc:          f.Desc,
			Group:         f.Group,
			Default:       f.Default,
			Required:      f.Required,
			RequiredWhen:  f.RequiredWhen,
			RequiresFlags: f.RequiresFlags,
			ConflictsWith: f.ConflictsWith,
		})
	}
	for _, e := range c.Examples {
		out.Examples = append(out.Examples, ExampleJSON{Description: e.Desc, Command: e.Command})
	}
	return out
}

func commandIndex(picked []*Command) []CommandIndexJSON {
	children := make(map[string]int, len(picked))
	for _, c := range picked {
		if i := strings.LastIndex(c.Path, " "); i >= 0 {
			children[c.Path[:i]]++
		}
	}
	out := make([]CommandIndexJSON, 0, len(picked))
	for _, c := range picked {
		out = append(out, CommandIndexJSON{
			Path:            c.Path,
			Synopsis:        c.Synopsis,
			SubcommandCount: children[c.Path],
			Hidden:          c.Hidden,
		})
	}
	return out
}

func runCommands(inv clisurface.Invocation) error {
	output := inv.Output(color.IsInteractiveStdout())
	artifactFormat, splitDir := inv.Value("format"), inv.Value("split-dir")
	includeHidden := inv.Bool("all")
	pathPrefix, query := inv.Value("path"), inv.Value("search")
	paging := discoveryPaging{limit: 40, cursor: inv.Value("cursor")}
	if inv.Has("limit") {
		paging.limit, _ = strconv.Atoi(inv.Value("limit"))
	}
	if paging.limit < 1 {
		return fmt.Errorf("--limit must be at least one")
	}
	if artifactFormat == "markdown" && (inv.Has("limit") || inv.Has("cursor") || inv.Has("search")) {
		return fmt.Errorf("commands: markdown export is exhaustive; --search, --limit and --cursor apply to the index")
	}
	if artifactFormat != "" && artifactFormat != "markdown" {
		return fmt.Errorf("commands: --format must be markdown")
	}
	if splitDir != "" {
		if artifactFormat != "markdown" {
			return fmt.Errorf("commands: --split-dir requires --format markdown")
		}

		if pathPrefix != "" {
			return fmt.Errorf("commands: --split-dir writes the full reference and conflicts with --path")
		}
	}

	sorted := make([]*Command, len(allCommands))
	copy(sorted, allCommands)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	prefix := strings.TrimSpace(pathPrefix)
	if blankPathFilter(pathPrefix, prefix) {
		return unmatchedPathError(pathPrefix, 0)
	}
	picked := []*Command{}
	hiddenMatches := 0
	for _, c := range sorted {
		if !matchesCommandPath(c.Path, prefix) {
			continue
		}

		if c.Hidden && !includeHidden {
			hiddenMatches++
			continue
		}
		picked = append(picked, c)
	}
	if len(picked) == 0 && prefix != "" {
		return unmatchedPathError(prefix, hiddenMatches)
	}

	if artifactFormat == "markdown" {
		full := make([]CommandJSON, 0, len(picked))
		for _, c := range picked {
			full = append(full, toCommandJSON(c))
		}
		if splitDir != "" {
			return writeSplitMarkdownOutput(splitDir, full, output)
		}
		return writeText(os.Stdout, "artifact", renderCommandsMarkdown(full), output)
	}

	visible := make([]*Command, 0, len(sorted))
	for _, c := range sorted {
		if !c.Hidden || includeHidden {
			visible = append(visible, c)
		}
	}
	index := make(map[string]CommandIndexJSON, len(visible))
	for _, row := range commandIndex(visible) {
		index[row.Path] = row
	}
	filtered := make([]*Command, 0, len(picked))
	keys := []string{}
	for _, c := range picked {
		if matchesDiscoveryQuery(query, c.Path+" "+c.Synopsis) {
			filtered = append(filtered, c)
			keys = append(keys, c.Path)
		}
	}
	start, end, page, err := paging.bounds(keys)
	if err != nil {
		return err
	}
	picked = filtered[start:end]

	switch strings.ToLower(output) {
	case "json":

		enc := json.NewEncoder(os.Stdout)
		for _, c := range picked {
			if err := enc.Encode(index[c.Path]); err != nil {
				return err
			}
		}
		return page.write(output)
	case "plain":
		for _, c := range picked {
			fmt.Println(c.Path)
		}
		return page.write(output)
	case "pretty":
		w := 0
		for _, c := range picked {
			if n := len(c.Path); n > w {
				w = n
			}
		}
		fmt.Printf("%s  %s\n",
			color.Bold(fmt.Sprintf("%-*s", w, "PATH")),
			color.Bold("SYNOPSIS"))
		for _, c := range picked {
			fmt.Printf("%-*s  %s\n", w, c.Path, color.Dim(c.Synopsis))
		}

		return page.write(output)
	default:
		return fmt.Errorf("unknown output format %q (valid: pretty, json, plain)", output)
	}
}

func matchesCommandPath(path, prefix string) bool {
	if prefix == "" {
		return true
	}
	return hasPathComponentPrefix(path, prefix) ||
		hasPathComponentPrefix(path, cmdSparkwing.Path+" "+prefix)
}

func hasPathComponentPrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+" ")
}

func blankPathFilter(raw, trimmed string) bool { return raw != "" && trimmed == "" }

func unmatchedPathError(prefix string, hiddenMatches int) error {
	if hiddenMatches > 0 {
		return fmt.Errorf("commands: --path %q matched only hidden commands; pass --all to list them", prefix)
	}
	return fmt.Errorf("commands: --path %q matched no command; `%s` lists command paths", prefix, followUpCommand("commands -o plain"))
}

func renderCommandsMarkdown(cmds []CommandJSON) string {
	var b strings.Builder
	b.WriteString(generatedPageMarker)
	b.WriteString("# CLI reference\n\n")
	b.WriteString("Complete listing of every `sparkwing` command, flag, and argument, " +
		"generated from the CLI's own command registry. For the conceptual " +
		"overview -- which binaries exist, the flag-naming rule, and what to " +
		"reach for when -- see [cli.md](cli.md).\n\n")
	for _, c := range cmds {
		writeCommandSection(&b, c, true)
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

const generatedPageMarker = "<!-- GENERATED from the CLI command registry by `sparkwing commands --format markdown --output plain`. Do not edit by hand; regenerate with `bash bin/gen-cli-docs.sh`. -->\n" +
	"<!-- markdownlint-disable MD004 MD007 MD030 MD032 -->\n"

func writeCommandSection(b *strings.Builder, c CommandJSON, withSubcommands bool) {
	{
		b.WriteString("## `" + c.Path + "`\n\n")
		if s := strings.TrimSpace(c.Synopsis); s != "" {
			b.WriteString(s + "\n\n")
		}
		if d := strings.TrimSpace(c.Description); d != "" {
			b.WriteString(descBlock(d) + "\n\n")
		}
		if d := strings.TrimSpace(c.Details); d != "" {
			b.WriteString(descBlock(d) + "\n\n")
		}
		if withSubcommands && len(c.Subcommands) > 0 {
			b.WriteString("### Subcommands\n\n")
			for _, s := range c.Subcommands {
				b.WriteString("- `" + s.Name + "` -- " + cell(s.Synopsis) + "\n")
			}
			b.WriteString("\n")
		}
		if len(c.PosArgs) > 0 {
			b.WriteString("### Arguments\n\n")
			for _, p := range c.PosArgs {
				req := "optional"
				if p.Required {
					req = "required"
				}
				b.WriteString("- `" + p.Name + "` (" + req + ") -- " + cell(p.Desc) + "\n")
			}
			b.WriteString("\n")
		}
		if len(c.Flags) > 0 {
			b.WriteString("### Flags\n\n")
			b.WriteString("| Flag | Description |\n|---|---|\n")
			for _, f := range c.Flags {
				name := "--" + f.Name
				if f.Short != "" {
					name = "-" + f.Short + ", --" + f.Name
				}
				if f.Argument != "" {
					name += " " + f.Argument
				}
				desc := f.Desc
				var extra []string
				if f.Required {
					extra = append(extra, "required")
				}
				if f.Default != "" {
					extra = append(extra, "default: "+f.Default)
				}
				if len(extra) > 0 {
					desc += " (" + strings.Join(extra, "; ") + ")"
				}
				b.WriteString("| `" + cell(name) + "` | " + cell(desc) + " |\n")
			}
			b.WriteString("\n")
		}
		if len(c.Examples) > 0 {
			b.WriteString("### Examples\n\n```sh\n")
			for i, e := range c.Examples {
				if i > 0 {
					b.WriteString("\n")
				}
				if e.Description != "" {
					b.WriteString("# " + e.Description + "\n")
				}
				b.WriteString(e.Command + "\n")
			}
			b.WriteString("```\n\n")
		}
	}
}

func splitCommandsMarkdown(cmds []CommandJSON) (map[string]string, error) {
	var root *CommandJSON
	var groupOrder []string
	groups := map[string][]CommandJSON{}
	for _, c := range cmds {
		fields := strings.Fields(c.Path)
		if len(fields) == 1 {
			c := c
			root = &c
			continue
		}
		g := fields[1]
		if g == "reference" {
			return nil, fmt.Errorf("command group %q collides with the cli-reference.md index page", g)
		}
		if _, ok := groups[g]; !ok {
			groupOrder = append(groupOrder, g)
		}
		groups[g] = append(groups[g], c)
	}
	sort.Strings(groupOrder)

	synopsis := func(g string) string {
		for _, c := range groups[g] {
			if c.Path == "sparkwing "+g {
				return c.Synopsis
			}
		}
		return ""
	}

	files := make(map[string]string, len(groups)+1)

	var idx strings.Builder
	idx.WriteString(generatedPageMarker)
	idx.WriteString("# CLI reference\n\n")
	idx.WriteString("Every `sparkwing` command, flag, and argument, generated from the " +
		"CLI's own command registry and split into one page per top-level " +
		"command group. For the conceptual overview -- which binaries exist, " +
		"the flag-naming rule, and what to reach for when -- see " +
		"[cli.md](cli.md).\n\n")
	idx.WriteString("## Command groups\n\n")
	for _, g := range groupOrder {
		line := "- [`sparkwing " + g + "`](cli-" + g + ".md)"
		if s := cell(synopsis(g)); s != "" {
			line += " -- " + s
		}
		idx.WriteString(line + "\n")
	}
	idx.WriteString("\n")
	if root != nil {
		writeCommandSection(&idx, *root, false)
	}
	files["cli-reference.md"] = strings.TrimRight(idx.String(), "\n") + "\n"

	for _, g := range groupOrder {
		var b strings.Builder
		b.WriteString(generatedPageMarker)
		b.WriteString("# CLI reference: sparkwing " + g + "\n\n")
		b.WriteString("Every `sparkwing " + g + "` command, flag, and argument, " +
			"generated from the CLI's own command registry. All command groups " +
			"are indexed in [cli-reference.md](cli-reference.md).\n\n")
		for _, c := range groups[g] {
			writeCommandSection(&b, c, true)
		}
		files["cli-"+g+".md"] = strings.TrimRight(b.String(), "\n") + "\n"
	}
	return files, nil
}

func writeSplitMarkdownOutput(dir string, cmds []CommandJSON, output string) error {
	files, err := splitCommandsMarkdown(cmds)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var wrote, unchanged, removed int
	for _, name := range names {
		path := filepath.Join(dir, name)
		// #nosec G703 -- this generator reads its own registry-derived names in the operator-selected output directory
		if prev, rerr := os.ReadFile(path); rerr == nil && string(prev) == files[name] {
			unchanged++
			continue
		}
		// #nosec G703 -- this generator writes its own registry-derived names in the operator-selected output directory
		if err := os.WriteFile(path, []byte(files[name]), 0o644); err != nil {
			return fmt.Errorf("commands: %w", err)
		}
		wrote++
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("commands: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "cli-") || !strings.HasSuffix(name, ".md") {
			continue
		}
		if _, ok := files[name]; ok {
			continue
		}
		// #nosec G703 -- ReadDir supplies a basename inside the operator-selected output directory
		data, rerr := os.ReadFile(filepath.Join(dir, name))
		if rerr != nil || !strings.HasPrefix(string(data), "<!-- GENERATED from the CLI command registry") {
			continue
		}
		// #nosec G703 -- only generated pages enumerated inside the operator-selected output directory are removed
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("commands: %w", err)
		}
		fmt.Fprintf(os.Stderr, "removed stale generated page %s\n", opsview.DisplayText(filepath.Join(dir, name)))
		removed++
	}
	if output == "json" {
		return json.NewEncoder(os.Stdout).Encode(struct {
			Kind      string `json:"kind"`
			Directory string `json:"directory"`
			Written   int    `json:"written"`
			Unchanged int    `json:"unchanged"`
			Removed   int    `json:"removed"`
		}{"artifact", dir, wrote, unchanged, removed})
	}
	if output == "plain" {
		fmt.Println(dir)
		return nil
	}
	fmt.Printf("cli reference: wrote %d, unchanged %d, removed %d page(s) in %s\n", wrote, unchanged, removed, opsview.DisplayText(dir))
	return nil
}

func descBlock(s string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		t := strings.TrimLeft(ln, " \t")
		if strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "### ") || strings.HasPrefix(t, ">") {
			indent := ln[:len(ln)-len(t)]
			lines[i] = indent + "\\" + t
		}
	}
	return strings.Join(lines, "\n")
}

func cell(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", "\\|")
	return strings.TrimSpace(s)
}
