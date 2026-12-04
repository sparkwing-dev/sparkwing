//go:build unix

package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runners"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
)

const cloudGeneratedProgram = `package main

import (
    "context"
    sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

func ran(name string) func(context.Context) error {
    return func(ctx context.Context) error { sw.Info(ctx, "%s ran", name); return nil }
}

type fanout struct{ sw.Base }

func (fanout) Plan(_ context.Context, p *sw.Plan, _ sw.NoInputs, _ sw.RunContext) error {
    sw.Job(p, "fanout", ran("fanout")).Generate(func(_ context.Context, plan *sw.Plan) error {
        for _, shard := range []string{"shard-a", "shard-b", "shard-c"} {
            sw.Job(plan, shard, ran(shard))
        }
        return nil
    })
    return nil
}

type crossSource struct{ sw.Base }

func (crossSource) Plan(_ context.Context, p *sw.Plan, _ sw.NoInputs, _ sw.RunContext) error {
    left := sw.Job(p, "left", ran("left"))
    leftGenerator := left.Generate(func(_ context.Context, plan *sw.Plan) error {
        sw.Job(plan, "left-child", ran("left-child"))
        return nil
    })
    sw.Job(p, "right", ran("right")).Generate(func(_ context.Context, plan *sw.Plan) error {
        sw.Job(plan, "right-child", ran("right-child")).Needs(left).NeedsGenerated(leftGenerator)
        return nil
    })
    return nil
}

func main() {
    sw.Register("fanout", func() sw.Pipeline[sw.NoInputs] { return fanout{} })
    sw.Register("cross-source", func() sw.Pipeline[sw.NoInputs] { return crossSource{} })
    sw.Main()
}
`

func TestCloudGeneratedJobsWithSiblingsRunToCompletion(t *testing.T) {
	requireCloudGeneratedSuccess(t, "fanout", "fanout", "shard-a", "shard-b", "shard-c")
}

func TestCloudGeneratedJobNeedingAnotherSourcesGeneratorRunsToCompletion(t *testing.T) {
	requireCloudGeneratedSuccess(t, "cross-source", "left", "left-child", "right", "right-child")
}

func requireCloudGeneratedSuccess(t *testing.T, pipeline string, jobs ...string) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: compiles an SDK fixture and hosts every unit on the Cloud path; the full suite runs it")
	}
	for _, dialect := range []struct {
		name string
		open controllerStore
	}{{"sqlite", sqliteControllerStore}, {"postgres", postgresControllerStore}} {
		t.Run(dialect.name, func(t *testing.T) { requireCloudGeneratedSuccessOn(t, dialect.open, pipeline, jobs...) })
	}
}

func requireCloudGeneratedSuccessOn(t *testing.T, open controllerStore, pipeline string, jobs ...string) {
	t.Helper()
	detail := hostCloudRun(t, open, pipeline)
	outcomes := map[string]controllerwire.JobDetail{}
	for _, job := range detail.Jobs {
		outcomes[job.ID] = job
	}
	var failures []string
	for _, id := range jobs {
		if job := outcomes[id]; job.Outcome != string(runstate.NodeSuccess) {
			failures = append(failures, fmt.Sprintf("%s: status=%s outcome=%s reason=%s error=%q", id, job.Status, job.Outcome, job.Reason, job.Error))
		}
	}
	if detail.Status != string(runstate.RunSuccess) || len(detail.Jobs) != len(jobs) || len(failures) > 0 {
		t.Fatalf("Cloud run %s finished %s with %d jobs:\n%s", pipeline, detail.Status, len(detail.Jobs), strings.Join(failures, "\n"))
	}
}

func hostCloudRun(t *testing.T, open controllerStore, pipeline string) controllerwire.RunDetail {
	t.Helper()
	repo := sdkFixtureRepo(t, "pipelines:\n  - name: fanout\n    entrypoint: fanout\n  - name: cross-source\n    entrypoint: cross-source\n", cloudGeneratedProgram)
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	f := cloudDispatchSetupIn(t, open, true, repo, pipeline)
	created, err := f.member.CreateRun(t.Context(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	cloud := newCloudDispatchLauncher(t, f)
	home := t.TempDir()
	// hack: run-node refuses development builds and waits for Docker, so each exchanged unit runs on the native host
	// it composes.
	host := runners.NativeHosting(runners.NativeHostingConfig{
		Home: home, Controller: client.EngineOptions{URL: f.endpoint}, SubmitAccept: procenv.SubmitAcceptAll(),
		Source: func(_ context.Context, unit controllerwire.ClaimedUnit, connection client.EngineOptions) (source.Options, error) {
			return localAwardSourceOptions(home, unit, connection)
		},
	})
	for range 16 {
		detail, err := f.member.ReadRun(t.Context(), created.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if state := runstate.RunState(detail.Status); state != runstate.RunPending && state != runstate.RunRunning {
			return detail
		}
		launched, err := cloud.bootstrap(t, host)
		if !launched {
			t.Fatalf("Cloud run %s is %s but the launcher claimed nothing: %v", pipeline, detail.Status, err)
		}
		if err != nil {
			t.Logf("Cloud unit ended with: %v", err)
		}
		cloud.finish(t)
	}
	t.Fatalf("Cloud run %s did not finish within 16 units", pipeline)
	return controllerwire.RunDetail{}
}
