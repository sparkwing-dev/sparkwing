package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/ndjson"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	"golang.org/x/mod/semver"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"

	"github.com/sparkwing-dev/sparkwing/pkg/color"
	"github.com/sparkwing-dev/sparkwing/pkg/docs"
)

func runDocsMigrations(inv clisurface.Invocation) error {
	from, to := inv.Value("from"), inv.Value("to")
	output := inv.Output(color.IsInteractiveStdout())
	wf := docsWebFlags{web: inv.Bool("web"), version: inv.Value("version"), noCache: inv.Bool("no-cache")}
	between := inv.Has("from") || inv.Has("to")
	if between && inv.Has("version") {
		return &clisurface.UsageError{Path: inv.Command.Path, Message: "--version and --from/--to are mutually exclusive"}
	}
	switch {
	case between:
		return docsMigrationsBetween(from, to, wf, output)
	case wf.version != "":
		return docsMigrationsRead(wf, output)
	}
	return docsMigrationsList(wf, output)
}

func docsMigrationsList(wf docsWebFlags, output string) error {
	ctx, cancel := newWebContext()
	defer cancel()
	if !wf.web {
		entries := docs.MigrationsList()
		if err := renderMigrationsList(entries, output); err != nil {
			return err
		}
		renderStaleCLIHint(entries, output)
		return nil
	}
	client := docs.NewWebClient()
	client.NoCache = wf.noCache
	entries, err := client.MigrationIndex(ctx)
	if err != nil {
		return fmt.Errorf("docs migrations --web: %w", err)
	}
	return renderMigrationsList(entries, output)
}

func docsMigrationsRead(wf docsWebFlags, output string) error {
	if !semver.IsValid(wf.version) {
		return fmt.Errorf("docs migrations: %q is not a valid semver (e.g. v0.4.0); run `%s` to see available versions", wf.version, followUpCommand("docs migrations"))
	}

	ctx, cancel := newWebContext()
	defer cancel()

	var body string
	if wf.web {
		resolution, err := resolveSource(ctx, wf)
		if err != nil {
			return err
		}
		printDiscoveryWarning(resolution)
		b, ferr := fetchMigrationWeb(ctx, resolution)
		if ferr != nil {
			return ferr
		}
		body = b
	} else {
		b, err := docs.MigrationsRead(wf.version)
		if err != nil {
			var sb strings.Builder
			fmt.Fprintf(&sb, "%v\n\navailable versions in this binary:\n", err)
			for _, e := range docs.MigrationsList() {
				fmt.Fprintf(&sb, "  %s\n", e.Version)
			}
			sb.WriteString("\nRerun with --web to fetch from sparkwing.dev.")
			return errors.New(sb.String())
		}
		body = b
	}

	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return writeText(os.Stdout, "document", body, output)
}

func docsMigrationsBetween(from, to string, wf docsWebFlags, output string) error {
	if from != "" && !semver.IsValid(from) {
		return fmt.Errorf("docs migrations: --from %q is not a valid version (use vX.Y.Z)", from)
	}
	if to != "" && !semver.IsValid(to) {
		return fmt.Errorf("docs migrations: --to %q is not a valid version (use vX.Y.Z)", to)
	}
	if from != "" && to != "" && semver.Compare(from, to) > 0 {
		fmt.Fprintf(os.Stderr, "%s: --from (%s) is newer than --to (%s); did you swap the args?\n",
			color.Dim("warning"), from, to)
	}

	ctx, cancel := newWebContext()
	defer cancel()

	var entries []docs.MigrationEntry
	var bodyFetcher func(version string) (string, error)

	if wf.web {
		client := docs.NewWebClient()
		client.NoCache = wf.noCache
		all, err := client.MigrationIndex(ctx)
		if err != nil {
			return fmt.Errorf("docs migrations --web: %w", err)
		}
		entries = filterAndOrderBetween(all, from, to)
		bodyFetcher = func(version string) (string, error) {
			return client.Migration(ctx, version)
		}
	} else {
		picked, err := docs.MigrationsBetween(from, to)
		if err != nil {
			return fmt.Errorf("docs migrations: %w", err)
		}
		entries = picked
		bodyFetcher = docs.MigrationsRead
	}

	body, err := renderBetweenMarkdown(from, to, entries, bodyFetcher)
	if err != nil {
		return fmt.Errorf("docs migrations: %w", err)
	}
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return writeText(os.Stdout, "document", body, output)
}

func filterAndOrderBetween(all []docs.MigrationEntry, from, to string) []docs.MigrationEntry {
	if from == "" {
		from = "v0.0.0"
	}
	if to == "" {
		newest := ""
		for _, e := range all {
			if newest == "" || semver.Compare(e.Version, newest) > 0 {
				newest = e.Version
			}
		}
		to = newest
	}
	if !semver.IsValid(from) || !semver.IsValid(to) {
		return nil
	}
	var picked []docs.MigrationEntry
	for _, e := range all {
		if !semver.IsValid(e.Version) {
			continue
		}
		if semver.Compare(e.Version, from) > 0 && semver.Compare(e.Version, to) <= 0 {
			picked = append(picked, e)
		}
	}
	for i := 1; i < len(picked); i++ {
		for j := i; j > 0 && semver.Compare(picked[j-1].Version, picked[j].Version) > 0; j-- {
			picked[j-1], picked[j] = picked[j], picked[j-1]
		}
	}
	return picked
}

func renderBetweenMarkdown(from, to string, entries []docs.MigrationEntry, fetch func(string) (string, error)) (string, error) {
	var b strings.Builder
	displayFrom := from
	if displayFrom == "" {
		displayFrom = "v0.0.0"
	}
	displayTo := to
	if displayTo == "" && len(entries) > 0 {
		displayTo = entries[len(entries)-1].Version
	}
	if displayTo == "" {
		displayTo = "(latest)"
	}
	fmt.Fprintf(&b, "# Migration: %s -> %s\n\n", displayFrom, displayTo)
	switch len(entries) {
	case 0:
		b.WriteString("(no migration guides apply in this range)\n")
		return b.String(), nil
	case 1:
		b.WriteString("(1 guide applies in this range)\n\n")
	default:
		fmt.Fprintf(&b, "(%d guides apply in this range)\n\n", len(entries))
	}
	for i, e := range entries {
		body, err := fetch(e.Version)
		if err != nil {
			return "", err
		}
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("---\n\n")
		b.WriteString(strings.TrimSpace(body))
		b.WriteString("\n")
	}
	return b.String(), nil
}

func renderMigrationsList(entries []docs.MigrationEntry, output string) error {
	switch strings.ToLower(output) {
	case "json":

		return ndjson.Write(os.Stdout, entries)
	case "plain":
		for _, e := range entries {
			fmt.Println(e.Version)
		}
		return nil
	case "pretty", "table", "":
		if len(entries) == 0 {
			fmt.Println(color.Dim("(no migration guides in this binary)"))
			return nil
		}
		verW := len("VERSION")
		dateW := len("DATE")
		for _, e := range entries {
			if n := len(e.Version); n > verW {
				verW = n
			}
			if n := len(e.Date); n > dateW {
				dateW = n
			}
		}
		fmt.Printf("%s  %s  %s  %s\n",
			color.Bold(fmt.Sprintf("%-*s", verW, "VERSION")),
			color.Bold(fmt.Sprintf("%-*s", dateW, "DATE")),
			color.Bold(fmt.Sprintf("%7s", "BYTES")),
			color.Bold("SUMMARY"))
		for _, e := range entries {
			const summaryCap = 70
			summary := opsview.DisplayText(e.Summary, summaryCap)
			fmt.Printf("%-*s  %-*s  %7d  %s\n",
				verW, e.Version,
				dateW, e.Date,
				e.Bytes,
				color.Dim(summary))
		}
		return nil
	default:
		return fmt.Errorf("unknown output format %q (valid: pretty, json, plain)", output)
	}
}

func renderStaleCLIHint(entries []docs.MigrationEntry, output string) {
	if strings.ToLower(output) == "json" || strings.ToLower(output) == "plain" {
		return
	}
	if len(entries) == 0 {
		return
	}
	cliVersion := installedVersion()
	if !semver.IsValid(cliVersion) {
		return
	}
	newest := entries[0].Version
	if semver.Compare(cliVersion, newest) >= 0 {
		return
	}
	fmt.Fprintf(os.Stderr,
		"%s this CLI is at %s; the newest embedded migration guide is %s. "+
			"Install a newer CLI (`%s`) to ensure you see every guide that applies.\n",
		color.Dim("note:"), cliVersion, newest, followUpCommand("update"))
}
