package nodeproto

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestValidatePlanRefusesJobsWhoseLogsCannotBeStored(t *testing.T) {
	atLimit := strings.Repeat("a", 255)
	tooLong := func(id string, size int) string {
		return fmt.Sprintf(`job ID %q takes %d bytes as a log directory name, over the limit of 255; shorten it (letters, digits, "-" and "." take 1 byte, every other byte takes 3)`, id, size)
	}
	sameCase := func(first, second string) string {
		return fmt.Sprintf("job IDs %q and %q differ only by letter case, so their logs share a directory on a case-insensitive filesystem; rename one", first, second)
	}
	for _, tc := range []struct {
		name     string
		existing []string
		jobs     []string
		replay   bool
		at       string
		want     string
	}{
		{name: "at the limit", jobs: []string{atLimit}},
		{name: "escaped to the limit", jobs: []string{strings.Repeat("_", 85)}},
		{name: "one byte over", jobs: []string{"ok", atLimit + "a"}, at: "jobs[1].id", want: tooLong(atLimit+"a", 256)},
		{name: "over only once escaped", jobs: []string{strings.Repeat("_", 86)}, at: "jobs[0].id", want: tooLong(strings.Repeat("_", 86), 258)},
		{name: "multibyte over once escaped", jobs: []string{strings.Repeat("é", 43)}, at: "jobs[0].id", want: tooLong(strings.Repeat("é", 43), 258)},
		{name: "letter case only", jobs: []string{"Build/Linux", "test", "build/linux"}, at: "jobs[2].id", want: sameCase("Build/Linux", "build/linux")},
		{name: "case of a letter that is escaped", jobs: []string{"É", "é"}},
		{name: "one run's spelling", jobs: []string{"Deploy"}},
		{name: "another run's spelling", jobs: []string{"deploy"}},
		{name: "different names", jobs: []string{"build-a", "Build-b", "build_a"}},
		{name: "generated over the limit", existing: []string{"source"}, jobs: []string{atLimit + "a"}, at: "jobs[0].id", want: tooLong(atLimit+"a", 256)},
		{name: "generated against accepted", existing: []string{"source", "Build"}, jobs: []string{"build"}, at: "jobs[0].id", want: sameCase("Build", "build")},
		{name: "generated against generated", existing: []string{"source"}, jobs: []string{"Shard-a", "shard-A"}, at: "jobs[1].id", want: sameCase("Shard-a", "shard-A")},
		{name: "beside accepted names that differ by case", existing: []string{"source", "Build", "build"}, jobs: []string{"innocent"}},
		{name: "beside an accepted name over the limit", existing: []string{"source", atLimit + "a"}, jobs: []string{"innocent"}},
		{name: "replayed plan", replay: true, jobs: []string{"Build", "build", atLimit + "a"}},
		{name: "replayed expansion", replay: true, existing: []string{"source", "Build", "BUILD"}, jobs: []string{"build", atLimit + "a"}},
		{name: "generated at the limit", existing: []string{"source"}, jobs: []string{atLimit}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			context := planContext()
			context.Replay = tc.replay
			for _, id := range tc.existing {
				job := nodewire.JobSpec{ID: id, Steps: []nodewire.StepSpec{{ID: "run"}}}
				if id == "source" {
					job.Closures.Generate = []string{"fanout"}
				}
				context.ExistingJobs = append(context.ExistingJobs, job)
			}
			var plan nodewire.PlanDoc
			for _, id := range tc.jobs {
				job := nodewire.JobSpec{ID: id, Steps: []nodewire.StepSpec{{ID: "run"}}}
				if tc.existing != nil {
					context.Expansion, context.SourceJob, job.Groups = true, "source", []string{"fanout"}
				}
				plan.Jobs = append(plan.Jobs, job)
			}
			raw, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				checkPlan(t, string(raw), context, "")
				return
			}
			_, err = ValidatePlan(raw, context)
			var failure *apierr.Error
			if want := "invalid plan at " + tc.at + ": " + tc.want; !errors.As(err, &failure) || failure.Code != apierr.PlanInvalid || failure.Message != want {
				t.Fatalf("ValidatePlan error = %v, want %s", err, want)
			}
		})
	}
}
