package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestDetachedRequestIDSurvivesRealPreparationIntakeAndRetry(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 5.8s measured in the short class; the full suite runs it")
	}
	connection := productionLocalPolicyClient(t)
	home := t.TempDir()
	t.Setenv("SPARKWING_HOME", home)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	repo := initSnapshotRepo(t)
	runSnapshotGit(t, repo, "commit", "--allow-empty", "-m", "initial")
	dir := filepath.Join(repo, ".sparkwing")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeSDKFixture(t, dir, `package main
import (
 "context"
 sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)
type pipeline struct{ sw.Base }
func (pipeline) Plan(_ context.Context, p *sw.Plan, _ sw.NoInputs, _ sw.RunContext) error {
 sw.Job(p, "verify", func(context.Context) error { return nil })
 return nil
}
func main() { sw.Register("check", func() sw.Pipeline[sw.NoInputs] { return pipeline{} }); sw.Main() }
`)
	writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", "pipelines:\n  - name: check\n    entrypoint: check\n", 0o600)
	runSnapshotGit(t, repo, "add", ".")
	runSnapshotGit(t, repo, "commit", "-qm", "pipeline")
	snapshots, err := nodehost.NewFileEnvironmentSnapshots(filepath.Join(home, "environments"))
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := prepareNativeLocalRun(t.Context(), home, dir, "check", os.Environ(), snapshots, runFlags{})
	if err != nil {
		t.Fatal(err)
	}
	flags, args := parseRunFlagsArgs([]string{"--detach", "--request-id=trace-42", "--agent=claude-code:land-agent"})
	request, err := prepareLocalRunRequest(t.Context(), prepared, flags, args)
	if err != nil {
		t.Fatal(err)
	}
	checkRequestID(t, request.Request, "trace-42")
	if request.Request.Agent != "claude-code:land-agent" {
		t.Fatalf("prepared request agent = %q", request.Request.Agent)
	}
	controller, err := client.NewEngineClient(connection)
	if err != nil {
		t.Fatal(err)
	}
	first, err := controller.CreateRun(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	checkRequestID(t, first, "trace-42")
	if first.Inputs.Agent != "claude-code:land-agent" {
		t.Fatalf("admitted agent = %q", first.Inputs.Agent)
	}
	claimed, err := controller.Claim(t.Context(), controllerwire.ClaimRequest{RunID: first.RunID, Kinds: []capability.UnitKind{capability.UnitTrigger}, RunnerVersion: installedVersion()})
	if err != nil || claimed.Claim == nil {
		t.Fatalf("owner claim: %v", err)
	}
	second, err := controller.CreateRun(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if first.RunID == second.RunID || second.Replayed {
		t.Fatal("tracing ID deduplicated separate submissions")
	}
	carried, err := runspec.CarryRetry(runspec.RetryInput{Request: claimed.Claim.Request, Retrier: runspec.Actor{Kind: "local", ID: "uid:1000"}, SourceRunID: first.RunID})
	if err != nil {
		t.Fatal(err)
	}
	checkRequestID(t, carried.Request.Request, "trace-42")
	if carried.Request.Request.Agent != "claude-code:land-agent" {
		t.Fatalf("retry agent = %q", carried.Request.Request.Agent)
	}
	var output bytes.Buffer
	if err := emitLocalRunReceipt(&output, first, "json"); err != nil {
		t.Fatal(err)
	}
	checkRequestID(t, json.RawMessage(output.Bytes()), "trace-42")
}

func checkRequestID(t *testing.T, value any, want string) {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := json.Unmarshal(fields["request_id"], &got); err != nil || got != want {
		t.Fatalf("request_id=%q: %v", got, err)
	}
}
