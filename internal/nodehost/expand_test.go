package nodehost

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const testGenerator = "targets/generate/0"

func fanOutDoc() nodewire.PlanDoc {
	return nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "targets", Closures: nodewire.ClosureSpec{Generate: []string{testGenerator}}, Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "summary", Needs: deps("lint"), NeedsGenerated: []string{testGenerator}, Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "lint", Steps: []nodewire.StepSpec{{ID: "body"}}},
	}}
}

func evaluateExpansionBytes(t *testing.T, groups map[string]string, accepted ...string) (json.RawMessage, *store.ExpansionFailure) {
	t.Helper()
	input, state, dependencies, process := evaluationFixture(t)
	state.nodes = map[string]runstate.NodeRow{}
	for _, id := range accepted {
		job := nodewire.JobSpec{ID: id, Steps: []nodewire.StepSpec{{ID: "body"}}}
		raw, err := json.Marshal(job)
		if err != nil {
			t.Fatal(err)
		}
		state.nodes[id] = runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(id)}, Spec: raw}
		input.Accepted.Plan.Jobs = append(input.Accepted.Plan.Jobs, job)
	}
	hash, err := runspec.CanonicalHash(input.Accepted.Plan)
	if err != nil {
		t.Fatal(err)
	}
	var spec runspec.Spec
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	spec.PlanHash, input.Accepted.PlanHash = hash, string(hash)
	if input.Accepted.Spec, err = json.Marshal(spec); err != nil {
		t.Fatal(err)
	}
	state.accepted, process.plan, dependencies.Store = &input.Accepted, input.Accepted.Plan, recordedReplayStore{state}

	dependencies.Validation = nodeproto.ValidationContext{Placement: nodeproto.PlacementLocal, Secrets: noV2Secrets{}}
	process.answer = func(_ context.Context, request nodewire.Request) (any, error) {
		if request.Op != nodewire.OpEval {
			return nil, nil
		}
		raw, ok := groups[request.Closure]
		if !ok {
			raw = `{"jobs":[]}`
		}
		return nodewire.EvalResult{Value: json.RawMessage(raw)}, nil
	}
	evaluator, err := newOwnerEvaluator(dependencies)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	body, _, failure, err := evaluator.evaluateExpansion(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if process.closed != 1 || process.cleaned != 1 || len(state.changes) != 0 {
		t.Fatal("expansion leaked a process or wrote unaccepted topology")
	}
	return body, failure
}

func TestOwnerExpansionValidatesOriginalBytesBeforeWrites(t *testing.T) {
	valid := `{"id":"child","deps":["build"],"groups":["first"],"steps":[{"id":"body"}]}`
	for name, raw := range map[string]string{
		"unknown":   strings.Replace(valid, `"id":"child"`, `"id":"child","ignored":true`, 1),
		"duplicate": strings.Replace(valid, `"id":"child"`, `"id":"discarded","id":"child"`, 1),
		"null":      strings.Replace(valid, `"deps":["build"]`, `"deps":["build"],"env":null`, 1),
		"cycle":     strings.Replace(valid, `["build"]`, `["build","child"]`, 1),
		"long name": strings.Replace(valid, `"id":"child"`, `"id":"`+strings.Repeat("a", 256)+`"`, 1),
		"case only": strings.Replace(valid, `"id":"child"`, `"id":"Build"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			body, failure := evaluateExpansionBytes(t, map[string]string{"first": `{"jobs":[` + raw + `]}`})
			if len(body) != 0 || failure == nil || failure.Code != apierr.PlanInvalid {
				t.Fatalf("body=%s failure=%+v", body, failure)
			}
		})
	}
}

func TestOwnerExpansionKeepsAcceptedJobNames(t *testing.T) {
	long := strings.Repeat("a", 256)
	for _, tc := range []struct {
		name     string
		accepted []string
		job      string
		refused  bool
	}{
		{"names that differ by case", []string{"Lint", "lint"}, "innocent", false},
		{"a name over the limit", []string{long}, "innocent", false},
		{"a new name that collides", []string{"Lint"}, "lint", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, failure := evaluateExpansionBytes(t, map[string]string{"first": `{"jobs":[{"id":"` + tc.job + `","groups":["first"],"steps":[{"id":"body"}]}]}`}, tc.accepted...)
			if tc.refused {
				if len(body) != 0 || failure == nil || failure.Code != apierr.PlanInvalid {
					t.Fatalf("body=%s failure=%+v, want plan_invalid", body, failure)
				}
				return
			}
			var plan nodewire.PlanDoc
			if failure != nil {
				t.Fatalf("failure=%+v", failure)
			}
			if err := json.Unmarshal(body, &plan); err != nil || len(plan.Jobs) != 1 || plan.Jobs[0].ID != tc.job {
				t.Fatalf("body=%s error=%v", body, err)
			}
		})
	}
}

func TestOwnerExpansionValidatesSourceBatchesTogether(t *testing.T) {
	first := `{"id":"one","deps":["build","two"],"groups":["first"],"steps":[{"id":"body"}]}`
	second := `{"id":"two","deps":["build"],"groups":["last"],"steps":[{"id":"body"}]}`
	for _, mode := range []string{"forward_dependency", "cycle", "recovery", "implicit_source"} {
		t.Run(mode, func(t *testing.T) {
			one, two := first, second
			switch mode {
			case "cycle":
				two = strings.Replace(two, `["build"]`, `["build","one"]`, 1)
			case "recovery":
				one = strings.Replace(one, `"deps":["build","two"]`, `"on_failure_of":"two"`, 1)
			case "implicit_source":
				one = strings.Replace(one, `"deps":["build","two"],`, ``, 1)
			}
			body, failure := evaluateExpansionBytes(t, map[string]string{"first": `{"jobs":[` + one + `]}`, "last": `{"jobs":[` + two + `]}`})
			if mode == "cycle" {
				if len(body) != 0 || failure == nil || failure.Code != apierr.PlanInvalid {
					t.Fatalf("cyclic body=%s failure=%+v", body, failure)
				}
			} else {
				var plan nodewire.PlanDoc
				if failure != nil || json.Unmarshal(body, &plan) != nil || len(plan.Jobs) != 2 {
					t.Fatalf("body=%s failure=%+v", body, failure)
				}
			}
		})
	}
}

func TestOwnerExpansionFanOutBoundary(t *testing.T) {
	for _, count := range []int{256, 257} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			jobs := make([]nodewire.JobSpec, count)
			for i := range jobs {
				jobs[i] = nodewire.JobSpec{ID: fmt.Sprintf("child-%d", i), Needs: []string{"build"}, Groups: []string{"first"}, Steps: []nodewire.StepSpec{{ID: "body"}}}
			}
			raw, err := json.Marshal(nodewire.PlanDoc{Jobs: jobs})
			if err != nil {
				t.Fatal(err)
			}
			body, failure := evaluateExpansionBytes(t, map[string]string{"first": string(raw)})
			if count == 256 {
				var plan nodewire.PlanDoc
				if failure != nil || json.Unmarshal(body, &plan) != nil || len(plan.Jobs) != count {
					t.Fatalf("count=%d body=%s failure=%+v", count, body, failure)
				}
			} else if len(body) != 0 || failure == nil {
				t.Fatalf("count=%d body=%s failure=%+v", count, body, failure)
			}
		})
	}
}

func FuzzGeneratorReplayPreservesEveryAcceptedDeclaration(f *testing.F) {
	f.Add("sibling", false, false, false)
	f.Add("changed", false, false, false)
	f.Add("sibling", true, false, false)
	f.Add("sibling", false, true, false)
	f.Add("sibling", false, false, true)
	f.Fuzz(func(t *testing.T, siblingID string, optional, add, partial bool) {
		source := nodewire.JobSpec{ID: "targets", Steps: []nodewire.StepSpec{{ID: "body"}}, Closures: nodewire.ClosureSpec{Generate: []string{testGenerator}}}
		jobs := []nodewire.JobSpec{
			{ID: "leaf", Groups: []string{testGenerator}, Needs: []string{"targets"}, Steps: []nodewire.StepSpec{{ID: "body"}}},
			{ID: "sibling", Groups: []string{testGenerator}, Needs: []string{"targets"}, Steps: []nodewire.StepSpec{{ID: "body"}}},
		}
		state := &executorStore{nodes: map[string]runstate.NodeRow{}}
		snapshot := store.RunSnapshot{Run: store.RunRow{Execution: runstate.Execution{ID: "run"}}}
		for _, job := range append([]nodewire.JobSpec{source}, jobs...) {
			raw, err := json.Marshal(job)
			if err != nil {
				t.Fatal(err)
			}
			hash, err := runspec.CanonicalHash(job)
			if err != nil {
				t.Fatal(err)
			}
			row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(job.ID)}, Spec: raw, SpecHash: string(hash)}
			state.nodes[job.ID] = row
			snapshot.Nodes = append(snapshot.Nodes, row)
		}
		body, err := json.Marshal(nodewire.PlanDoc{Jobs: jobs})
		if err != nil {
			t.Fatal(err)
		}
		hash, err := runspec.CanonicalHash(nodewire.PlanDoc{Jobs: jobs})
		if err != nil {
			t.Fatal(err)
		}
		snapshot.Expansions = []runstate.AcceptedExpansionRow{{Source: runspec.NodeRef{RunID: "run", NodeID: "targets"}, SourceGeneration: 1, Body: body, BodyHash: string(hash)}}
		if partial {
			delete(state.nodes, "sibling")
		}
		stored := len(state.nodes)
		jobs[1].ID, jobs[1].Optional = siblingID, optional
		if add {
			jobs = append(jobs, nodewire.JobSpec{ID: "extra", Groups: []string{testGenerator}, Needs: []string{"targets"}, Steps: []nodewire.StepSpec{{ID: "body"}}})
		}
		process := &executorProcess{answer: func(context.Context, nodewire.Request) (any, error) {
			raw, err := json.Marshal(nodewire.PlanDoc{Jobs: jobs})
			return nodewire.EvalResult{Value: raw}, err
		}}
		code := sdkCode{Store: state, Validation: nodeproto.ValidationContext{Placement: nodeproto.PlacementLocal, Secrets: noV2Secrets{}}}
		replayed, err := code.replaySource(t.Context(), &executorSession{process: process}, NodeInput{Accepted: AcceptedRun{RunID: "run", Spec: json.RawMessage(`{}`)}}, source, GeneratorReplay{SourceJob: "targets", SourceGeneration: 1, GeneratorID: testGenerator, Output: json.RawMessage("null")}, snapshot, []nodewire.JobSpec{source}, nil)
		unchanged := siblingID == "sibling" && !optional && !add && !partial
		if unchanged != (err == nil) || !unchanged && replayed != nil || len(state.nodes) != stored || len(state.changes) != 0 {
			t.Fatalf("generator replay changed accepted membership or a sibling declaration: %v", err)
		}
	})
}

func TestExpansionFansOutAndHoldsItsWaiter(t *testing.T) {
	fixture := newStoreHostFixture(t, fanOutDoc())
	children := make([]nodewire.JobSpec, 5)
	for i := range children {
		children[i] = nodewire.JobSpec{ID: fmt.Sprintf("test-%d", i), Needs: []string{"targets"}, Groups: []string{testGenerator}, Steps: []nodewire.StepSpec{{ID: "body"}}}
	}
	fixture.Host.Expand = func(context.Context, EvaluationInput, runstate.NodeRow, StorageBinding) (json.RawMessage, runspec.SecretRegistration, *store.ExpansionFailure, error) {
		raw, err := json.Marshal(nodewire.PlanDoc{Jobs: children})
		return raw, runspec.SecretRegistration{Version: 1}, nil, err
	}
	fixture.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
		if input.NodeID == "summary" {
			for _, child := range children {
				row, err := fixture.Tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(fixture.Accepted.RunID), NodeID: runspec.NodeID(child.ID)})
				if err != nil || row.Outcome != runstate.NodeSuccess {
					return fmt.Errorf("waiter ran before %s succeeded: %v", child.ID, err)
				}
			}
		}
		return fixture.report(ctx, input, runstate.NodeSuccess)
	})
	ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
	defer cancel()
	completion, err := fixture.Host.Run(ctx, fixture.Input)
	if err != nil || completion.Outcome != "success" {
		t.Fatalf("completion=%+v error=%v", completion, err)
	}
}

func TestExpansionFailureCancelsItsWaiter(t *testing.T) {
	for _, mode := range []string{"generator-error", "source-failed", "source-skipped"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newStoreHostFixture(t, fanOutDoc())
			fixture.Host.Expand = func(context.Context, EvaluationInput, runstate.NodeRow, StorageBinding) (json.RawMessage, runspec.SecretRegistration, *store.ExpansionFailure, error) {
				if mode != "generator-error" {
					t.Error("unsuccessful source evaluated a generator")
				}
				return nil, runspec.SecretRegistration{}, &store.ExpansionFailure{Code: apierr.SDKError, MaskedError: "generator panicked"}, nil
			}
			fixture.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
				if input.NodeID == "summary" {
					return fmt.Errorf("failed expansion released its waiter")
				}
				outcome := runstate.NodeSuccess
				if input.NodeID == "targets" {
					if mode == "source-failed" {
						outcome = runstate.NodeFailed
					}
					if mode == "source-skipped" {
						outcome = runstate.NodeSkipped
					}
				}
				return fixture.report(ctx, input, outcome)
			})
			ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
			defer cancel()
			completion, err := fixture.Host.Run(ctx, fixture.Input)
			wantRun, wantWaiter := "failed", runstate.NodeCancelled
			if mode == "source-skipped" {
				wantRun, wantWaiter = "success", runstate.NodeSkipped
			}
			if err != nil || completion.Outcome != wantRun {
				t.Fatalf("completion=%+v error=%v", completion, err)
			}
			snapshot, err := fixture.Tenant.ReadSnapshot(ctx, fixture.Accepted.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshot.Nodes) != 3 {
				t.Fatalf("refused expansion added nodes: %+v", snapshot.Nodes)
			}
			for _, row := range snapshot.Nodes {
				if row.Ref.NodeID == "summary" && (row.Outcome != wantWaiter || row.StartedAt != nil) {
					t.Fatalf("waiter=%+v", row)
				}
				if row.Ref.NodeID == "lint" && row.Outcome != runstate.NodeSuccess {
					t.Fatalf("independent job=%+v", row)
				}
			}
		})
	}
}
