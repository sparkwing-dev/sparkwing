package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func pipelineIdentityAt(dir, name string) (clisurface.PipelineIdentity, error) {
	cfg, err := projectconfig.Load(filepath.Join(dir, projectconfig.Filename))
	if err != nil {
		return clisurface.PipelineIdentity{}, err
	}
	return clisurface.ResolvePipeline(cfg, name)
}

func boundPipelineSchema(schemas []nodewire.PipelineDescription, identity clisurface.PipelineIdentity) (nodewire.PipelineDescription, error) {
	schema, err := findPipelineSchema(schemas, identity.Entrypoint)
	if err != nil {
		return schema, fmt.Errorf("pipeline %q: %w", identity.Name, err)
	}
	schema.Name = identity.Name
	return schema, nil
}

func findPipelineSchema(schemas []nodewire.PipelineDescription, pipelineName string) (nodewire.PipelineDescription, error) {
	if schema, found := (nodewire.DescribeDoc{Pipelines: schemas}).Pipeline(pipelineName); found {
		if schema.Error != nil {
			return nodewire.PipelineDescription{}, schema.Error
		}
		return schema, nil
	}
	return nodewire.PipelineDescription{}, fmt.Errorf("SDK describe does not declare the requested pipeline")
}

func parsePipelineArgs(schema nodewire.PipelineDescription, args []string) (map[string]string, error) {
	byName := map[string]nodewire.ArgumentDescription{}
	byShort := map[string]nodewire.ArgumentDescription{}
	for _, a := range schema.Args {
		byName[a.Name] = a
		if a.Short != "" {
			byShort[a.Short] = a
		}
	}
	out := map[string]string{}
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			return nil, fmt.Errorf("unexpected positional argument %q", tok)
		}
		dashes := "--"
		if !strings.HasPrefix(tok, dashes) {
			dashes = "-"
		}
		name := strings.TrimPrefix(tok, dashes)
		value, hasValue := "", false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name, value, hasValue = name[:eq], name[eq+1:], true
		}
		flagName := name
		arg, found := byName[name]
		if dashes == "-" {
			arg, found = byShort[name]
		}
		if !found && !schema.Extra {
			return nil, fmt.Errorf("unknown flag %s%s (run `%s` for valid flags)", dashes, name, followUpCommand("run %s --help", schema.Name))
		}
		if found {
			name = arg.Name
			if arg.Type == "bool" && !hasValue {
				value, hasValue = "true", true
			}
		}
		if !hasValue {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("flag %s%s expects a value", dashes, flagName)
			}
			i++
			value = args[i]
		}
		if found {
			arg.Name = flagName
			normalized, err := nodeproto.ValidateArgument(arg, value)
			if err != nil {
				return nil, err
			}
			value = normalized
		}
		out[name] = value
	}
	return out, nil
}

func validateRequestedPipelineArgs(gate *runspec.DeclarationGate, identity clisurface.PipelineIdentity, project *projectconfig.Config, requested map[string]string) error {
	inputs := settings.Inputs{Context: settings.Context{Submitter: true}, Flags: settings.Values{Args: requested}}
	if project != nil {
		if project.Defaults != nil {
			inputs.Defaults.Args = project.Defaults.Args
		}
		if pipeline := project.Registry().Find(identity.Name); pipeline != nil {
			inputs.Pipeline.Args = pipeline.Args
		}
	}
	effective, _, err := settings.Args(inputs)
	if err != nil {
		return err
	}
	_, err = gate.Resolve(identity.Entrypoint, effective, nil)
	return err
}

func printPipelineHelp(w io.Writer, schema runspec.PipelinePresentation, found *acceptedFlags, problem string) {
	if schema.Help != "" {
		fmt.Fprintf(w, "DESCRIPTION\n  %s\n\n", opsview.DisplayText(schema.Help))
	}
	fmt.Fprintf(w, "USAGE\n  sparkwing run %s [sparkwing flags]", opsview.DisplayText(schema.Name))
	if len(schema.Args) > 0 {
		fmt.Fprint(w, " --")
	}
	for _, a := range schema.Args {
		if a.Required {
			fmt.Fprintf(w, " --%s <%s>", opsview.DisplayText(a.Name), opsview.DisplayText(a.Type))
		}
	}
	if len(schema.Args) > 0 {
		fmt.Fprint(w, " [pipeline flags]")
	}
	if found == nil {
		fmt.Fprint(w, " [-- pipeline flags]")
	}
	fmt.Fprint(w, "\n\n")
	switch {
	case problem != "":
		fmt.Fprintf(w, "PIPELINE FLAGS\n  Not shown: %s\n\n", opsview.DisplayText(problem))
	case found == nil:
		fmt.Fprintf(w, "PIPELINE FLAGS\n  Not known yet: the newest %d runs of this pipeline on the local controller include no accepted run.\n  Run the pipeline once; its flags are then listed here.\n\n", flagRunsRead)
	case len(schema.Args) == 0:
		fmt.Fprintf(w, "No pipeline-specific flags as of run #%d in %s; the source may have changed since.\n\n", found.Run, opsview.DisplayText(found.Repository))
	default:
		fmt.Fprintf(w, "PIPELINE FLAGS (after --), as of run #%d in %s; the source may have changed since\n", found.Run, opsview.DisplayText(found.Repository))
		for _, a := range schema.Args {
			fmt.Fprintln(w, opsview.DisplayText(pipelineFlagLine(a)))
		}
		if schema.Extra {
			fmt.Fprintln(w, "  (additional unrecognized flags are forwarded to the pipeline)")
		}
		fmt.Fprintln(w)
	}
	if len(schema.Examples) > 0 {
		fmt.Fprintln(w, "EXAMPLES")
		for i, ex := range schema.Examples {
			if i > 0 {
				fmt.Fprintln(w)
			}
			if ex.Comment != "" {
				fmt.Fprintf(w, "  # %s\n", opsview.DisplayText(ex.Comment))
			}
			fmt.Fprintf(w, "  %s\n", opsview.DisplayText(ex.Command))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "SPARKWING FLAGS")
	for _, d := range cmdRun.Flags {
		head := "--" + d.Name
		if d.Short != "" {
			head = "-" + d.Short + ", " + head
		}
		if d.Argument != "" {
			head += " " + d.Argument
		}
		fmt.Fprintf(w, "  %-30s %s\n", head, d.Desc)
	}
	fmt.Fprintln(w, "\nSee `sparkwing run --help` for prose explanations of each sparkwing flag.")
}

func pipelineFlagLine(a nodewire.ArgumentDescription) string {
	tag := "[optional]"
	if a.Required {
		tag = "[required]"
	}
	head := "--" + a.Name
	if a.Short != "" {
		head = "-" + a.Short + ", " + head
	}
	head += " <" + a.Type + ">"
	var suffix strings.Builder
	if a.Default != nil && *a.Default != "" {
		fmt.Fprintf(&suffix, " (default: %s)", *a.Default)
	}
	if len(a.Enum) > 0 {
		fmt.Fprintf(&suffix, " [enum: %s]", strings.Join(a.Enum, "|"))
	}
	if a.Secret {
		suffix.WriteString(" [secret]")
	}
	if a.JobID != "" {
		fmt.Fprintf(&suffix, " [from job %s]", a.JobID)
	}
	return fmt.Sprintf("  %-30s %s %s  %s%s", head, tag, a.Type, a.Description, suffix.String())
}
