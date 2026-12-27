package nodehost

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/sparkwingruntime"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// ValidateStepRange rejects bounds that name unknown steps or select an empty path.
// safety: an unknown bound must fail before dispatch because running the full
// pipeline could deploy what the author meant to skip.
func ValidateStepRange(doc nodewire.PlanDoc, start, stop string) error {
	if start == "" && stop == "" {
		return nil
	}
	var known []string
	for _, n := range doc.Jobs {
		if len(n.Steps) > 0 {
			for _, st := range n.Steps {
				known = append(known, st.ID)
			}
		}
	}
	slices.Sort(known)
	known = slices.Compact(known)
	for _, bound := range [][2]string{{"--start-at", start}, {"--stop-at", stop}} {
		flag, id := bound[0], bound[1]
		if id == "" || slices.Contains(known, id) {
			continue
		}
		msg := fmt.Sprintf("sparkwing: %s %q references unknown step %q", flag, id, id)
		if s := sparkwingruntime.SuggestClosest(id, known); s != "" {
			msg += fmt.Sprintf("; did you mean %q?", s)
		}
		if len(known) == 0 {
			return fmt.Errorf("%s (no steps registered)", msg)
		}
		return fmt.Errorf("%s (available steps: %s)", msg, strings.Join(known, ", "))
	}
	for _, job := range doc.Jobs {
		if len(job.Steps) == 0 {
			continue
		}
		if len(StepRangeSkips(job.Steps, start, stop)) == len(job.Steps) {
			return fmt.Errorf("sparkwing: --start-at=%q --stop-at=%q selects no steps in job %q; bounds must follow a dependency path (use a single bound or omit both to run parallel steps)", start, stop, job.ID)
		}
	}
	return nil
}

// StepRangeSkips returns the exclusion reason for each step outside the selected
// dependency path. A bound belonging to another job does not constrain these steps.
func StepRangeSkips(steps []nodewire.StepSpec, start, stop string) map[string]string {
	if start == "" && stop == "" {
		return nil
	}
	parents := make(map[string][]string, len(steps))
	for _, st := range steps {
		parents[st.ID] = st.Needs
	}
	_, hasStart := parents[start]
	_, hasStop := parents[stop]
	hasStart, hasStop = hasStart && start != "", hasStop && stop != ""
	if !hasStart && !hasStop {
		return nil
	}
	var after, before map[string]bool
	if hasStart {
		children := make(map[string][]string, len(steps))
		for _, step := range steps {
			for _, need := range step.Needs {
				children[need] = append(children[need], step.ID)
			}
		}
		after = reachable(start, children)
	}
	if hasStop {
		before = reachable(stop, parents)
	}
	reason := rangeReason(start, stop)
	skips := map[string]string{}
	for _, st := range steps {
		if (hasStart && !after[st.ID]) || (hasStop && !before[st.ID]) {
			skips[st.ID] = reason
		}
	}
	return skips
}

// safety: only a job this accepts may save state under a key other runs read, or a later run trusts work nobody did.
// A dry run never counts, because a step marked SafeWithoutDryRun can still read the dry-run flag and do less.
func runsWholeJob(options runspec.Options, job nodewire.JobSpec) bool {
	return !options.DryRun.Value && len(StepRangeSkips(job.Steps, options.StartAt.Value, options.StopAt.Value)) == 0
}

func reachable(from string, adj map[string][]string) map[string]bool {
	out := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !out[id] {
			out[id] = true
			stack = append(stack, adj[id]...)
		}
	}
	return out
}

func rangeReason(start, stop string) string {
	switch {
	case start != "" && stop != "":
		return fmt.Sprintf("outside --start-at=%s --stop-at=%s range", start, stop)
	case start != "":
		return "upstream of --start-at=" + start
	}
	return "downstream of --stop-at=" + stop
}
