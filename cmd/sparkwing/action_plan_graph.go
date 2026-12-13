package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"
)

type planGraphDoc struct {
	Kind        string               `json:"kind"`
	Pipeline    string               `json:"pipeline"`
	DryRun      bool                 `json:"dry_run"`
	StartAt     string               `json:"start_at,omitempty"`
	StopAt      string               `json:"stop_at,omitempty"`
	Unavailable []string             `json:"unavailable"`
	Generators  []planGraphGenerator `json:"generators"`
	Jobs        []planGraphJob       `json:"jobs"`
}

type planGraphGenerator struct {
	ID         string `json:"id"`
	SourceJob  string `json:"source_job"`
	Kind       string `json:"kind"`
	Membership string `json:"membership"`
}

type planGraphJob struct {
	ID              string          `json:"id"`
	Needs           []string        `json:"needs"`
	NeedsIfPresent  []string        `json:"needs_if_present"`
	NeedsGenerated  []string        `json:"needs_generated"`
	OnFailureOf     string          `json:"on_failure_of,omitempty"`
	Approval        bool            `json:"approval,omitempty"`
	Guard           string          `json:"guard"`
	ContinueOnError bool            `json:"continue_on_error,omitempty"`
	Optional        bool            `json:"optional,omitempty"`
	FailurePolicy   string          `json:"failure_policy,omitempty"`
	Steps           []planGraphStep `json:"steps"`
}

type planGraphStep struct {
	ID              string   `json:"id"`
	Needs           []string `json:"needs"`
	Finally         bool     `json:"finally,omitempty"`
	ContinueOnError bool     `json:"continue_on_error,omitempty"`
	Optional        bool     `json:"optional,omitempty"`
	Risks           []string `json:"risks"`
	Guard           string   `json:"guard"`
	RangeSkip       string   `json:"range_skip,omitempty"`
	BodyMode        string   `json:"body_mode_if_reached"`
}

func previewPlanGraph(p planned, startAt, stopAt string, secrets nodeproto.SecretMatcher) (planGraphDoc, error) {
	if err := nodeproto.ValidateIdentifierSecret(p.pipeline, "pipeline", secrets); err != nil {
		return planGraphDoc{}, err
	}
	if err := nodehost.ValidateStepRange(p.doc, startAt, stopAt); err != nil {
		return planGraphDoc{}, err
	}
	doc := planGraphDoc{
		Kind: "plan_graph", Pipeline: p.pipeline, DryRun: p.dryRun, StartAt: startAt, StopAt: stopAt,
		Unavailable: []string{"generator_input_bindings", "generated_job_templates", "guard_input_bindings", "choice_paths", "runtime_outcomes"},
		Generators:  []planGraphGenerator{},
		Jobs:        make([]planGraphJob, 0, len(p.doc.Jobs)),
	}
	for jobIndex, job := range p.doc.Jobs {
		node := planGraphJob{
			ID: job.ID, Needs: append([]string{}, job.Needs...),
			NeedsIfPresent: append([]string{}, job.NeedsIfPresent...),
			NeedsGenerated: append([]string{}, job.NeedsGenerated...), OnFailureOf: job.OnFailureOf,
			Approval: job.Approval != nil, Guard: previewGuard(job.Closures.SkipIf),
			ContinueOnError: job.ContinueOnError, Optional: job.Optional, FailurePolicy: job.FailurePolicy,
			Steps: make([]planGraphStep, 0, len(job.Steps)),
		}
		for _, id := range job.Closures.Generate {
			doc.Generators = append(doc.Generators, planGraphGenerator{
				ID: id, SourceJob: job.ID, Kind: "opaque", Membership: "unknown",
			})
		}
		excluded := nodehost.StepRangeSkips(job.Steps, startAt, stopAt)
		for stepIndex, step := range job.Steps {
			for riskIndex, risk := range step.Risks {
				path := fmt.Sprintf("plan.jobs[%d].steps[%d].risks[%d]", jobIndex, stepIndex, riskIndex)
				if err := nodeproto.ValidateIdentifierSecret(risk, path, secrets); err != nil {
					return planGraphDoc{}, err
				}
			}
			bodyMode := "normal"
			if p.dryRun {
				switch {
				case step.HasDryRun:
					bodyMode = "dry_run_body"
				case step.SafeWithoutDryRun:
					bodyMode = "safe_real_body"
				default:
					bodyMode = "no_dry_run_body"
				}
			}
			node.Steps = append(node.Steps, planGraphStep{
				ID: step.ID, Needs: append([]string{}, step.Needs...),
				Finally: step.Finally, Risks: append([]string{}, step.Risks...),
				ContinueOnError: step.ContinueOnError, Optional: step.Optional,
				Guard: previewGuard(step.Closures.SkipIf), RangeSkip: excluded[step.ID], BodyMode: bodyMode,
			})
		}
		doc.Jobs = append(doc.Jobs, node)
	}
	return doc, nil
}

func previewGuard(closures []string) string {
	if len(closures) > 0 {
		return "unknown"
	}
	return "none_declared"
}

func writePlanGraph(doc planGraphDoc, output string) error {
	switch output {
	case "json":
		return json.NewEncoder(os.Stdout).Encode(doc)
	case "plain":
		for _, job := range doc.Jobs {
			if _, err := fmt.Fprintln(os.Stdout, job.ID); err != nil {
				return err
			}
		}
	default:
		printPin(doc.Pipeline)
		printPlanGraph(doc)
	}
	return nil
}

func printPlanGraph(doc planGraphDoc) {
	fmt.Printf("Plan graph: %s\n", opsview.DisplayText(doc.Pipeline))
	if doc.DryRun {
		fmt.Println("Mode: dry run")
	}
	if doc.StartAt != "" || doc.StopAt != "" {
		fmt.Printf("Range: --start-at=%s --stop-at=%s\n",
			opsview.DisplayText(orDashStr(doc.StartAt)), opsview.DisplayText(orDashStr(doc.StopAt)))
	}
	fmt.Printf("Unavailable: %s\n", strings.ReplaceAll(strings.Join(doc.Unavailable, ", "), "_", " "))
	if len(doc.Jobs) == 0 {
		fmt.Println("(no jobs)")
	}
	for _, g := range doc.Generators {
		fmt.Printf("  Generator %q from %q (%s, membership %s)\n", g.ID, g.SourceJob, g.Kind, g.Membership)
	}
	for _, job := range doc.Jobs {
		kind := "Job"
		if job.Approval {
			kind = "Approval"
		}
		fmt.Printf("  %s %q\n", kind, job.ID)
		printGraphList("needs", job.Needs, "    ")
		printGraphList("needs if present", job.NeedsIfPresent, "    ")
		printGraphList("needs generated", job.NeedsGenerated, "    ")
		if job.OnFailureOf != "" {
			fmt.Printf("    on failure of: %q\n", job.OnFailureOf)
		}
		if job.FailurePolicy != "" {
			fmt.Printf("    failure policy: %s\n", strings.ReplaceAll(job.FailurePolicy, "_", " "))
		}
		printGraphFailureFlags("    ", job.ContinueOnError, job.Optional)
		if job.Guard == "unknown" {
			fmt.Println("    SkipIf outcome unknown")
		}
		for _, step := range job.Steps {
			fmt.Printf("    Step %q [%s if reached]\n", step.ID, strings.ReplaceAll(step.BodyMode, "_", " "))
			printGraphList("needs", step.Needs, "      ")
			printGraphList("risks", step.Risks, "      ")
			printGraphFailureFlags("      ", step.ContinueOnError, step.Optional)
			if step.Finally {
				fmt.Println("      finally")
			}
			if step.Guard == "unknown" {
				fmt.Println("      SkipIf outcome unknown")
			}
			if step.RangeSkip != "" {
				fmt.Printf("      excluded by range: %s\n", opsview.DisplayText(step.RangeSkip))
			}
		}
	}
}

func printGraphList(label string, ids []string, indent string) {
	if len(ids) > 0 {
		fmt.Printf("%s%s: %s\n", indent, label, opsview.DisplayText(strings.Join(ids, ", ")))
	}
}

func printGraphFailureFlags(indent string, continueOnError, optional bool) {
	if continueOnError {
		fmt.Println(indent + "continue on error")
	}
	if optional {
		fmt.Println(indent + "optional")
	}
}
