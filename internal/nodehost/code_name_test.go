package nodehost

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/builtcode"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

const codeTestMeasure = `{"measure":"a/b/c/d","host":"go1 os/arch"}`

func TestOwnerSealsTheCodeNameWithThePlan(t *testing.T) {
	f, h, in := newOwnerFixture(t, false)
	identity := engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}}
	h.Acquire = func(context.Context, RunInput) (*source.Entry, error) {
		return &source.Entry{Engine: engine.Resolved{Identity: identity}, Code: json.RawMessage(codeTestMeasure)}, nil
	}
	if _, err := h.Run(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	want := builtcode.Decide(identity, json.RawMessage(codeTestMeasure))
	if got := f.accepted.Seal.Resolved.Code; got == nil || *got != *want || want.Name == "" {
		t.Fatalf("sealed code = %+v, want %+v", got, want)
	}
}

// safety: a hooked job has a skip predicate and a memo key, which are pipeline processes of their own.
func namedJob(t *testing.T, code *runspec.CodeName, hooked bool) (NodeInput, *executorStore, ExecutorDependencies, *[]*executorProcess) {
	t.Helper()
	input, s, deps, processes := executorFixture(t)
	job := input.Accepted.Plan.Jobs[0]
	if hooked {
		job.Memo, job.Closures = &nodewire.MemoSpec{}, nodewire.ClosureSpec{SkipIf: []string{"skip"}, MemoKey: "memo"}
	}
	input.Accepted.Plan.Jobs = []nodewire.JobSpec{job}
	planHash, err := runspec.CanonicalHash(input.Accepted.Plan)
	if err != nil {
		t.Fatal(err)
	}
	jobHash, err := runspec.CanonicalHash(job)
	if err != nil {
		t.Fatal(err)
	}
	var spec runspec.Spec
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	spec.PlanHash, spec.Resolved.Code = planHash, code
	if input.Accepted.Spec, err = json.Marshal(spec); err != nil {
		t.Fatal(err)
	}
	input.Accepted.PlanHash, input.SpecHash = string(planHash), string(jobHash)
	s.accepted = &input.Accepted
	s.row.SpecHash = string(jobHash)
	if s.row.Spec, err = json.Marshal(job); err != nil {
		t.Fatal(err)
	}
	return input, s, deps, processes
}

func requireRefusedJob(t *testing.T, err error, s *executorStore, processes *[]*executorProcess) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("err = %v", err)
	}
	if len(*processes) != 0 || len(s.changes) != 1 {
		t.Fatalf("processes=%d changes=%+v", len(*processes), s.changes)
	}
	if result := s.changes[0].Extra.Result; result == nil || result.Outcome != runstate.NodeFailed || !strings.Contains(result.MaskedError, "changed") {
		t.Fatalf("stored result = %+v", result)
	}
}

func TestNodeExecutorRefusesAnotherProgramUnderANamedRun(t *testing.T) {
	for label, tt := range map[string]struct {
		sealed *runspec.CodeName
		code   string
		fails  bool
	}{
		"same":        {sealed: &runspec.CodeName{Name: "name", Measure: "a/b/c/d"}, code: codeTestMeasure},
		"other":       {sealed: &runspec.CodeName{Name: "name", Measure: "a/b/c/e"}, code: codeTestMeasure, fails: true},
		"unmeasured":  {sealed: &runspec.CodeName{Name: "name", Measure: "a/b/c/d"}, fails: true},
		"unknown run": {sealed: &runspec.CodeName{Unknown: "why"}, code: codeTestMeasure},
	} {
		t.Run(label, func(t *testing.T) {
			input, s, deps, processes := namedJob(t, tt.sealed, tt.fails)
			input.Entry.Code = json.RawMessage(tt.code)
			host, err := NewNodeExecutor(deps)
			if err != nil {
				t.Fatal(err)
			}
			err = host.Execute(context.Background(), input)
			if !tt.fails {
				if err != nil || len(*processes) == 0 {
					t.Fatalf("err=%v processes=%d", err, len(*processes))
				}
				return
			}
			requireRefusedJob(t, err, s, processes)
		})
	}
}

func TestEveryJobProcessIsToldTheCodeName(t *testing.T) {
	input, _, deps, _ := namedJob(t, &runspec.CodeName{Name: "source-name", Measure: "a/b/c/d"}, true)
	input.Entry.Code = json.RawMessage(codeTestMeasure)
	var told []string
	start := deps.Start
	deps.Start = func(ctx context.Context, in NodeInput, progress ExecutorActivity) (ExecutorProcess, error) {
		told = append(told, in.RouteBinding.CodeName)
		return start(ctx, in, progress)
	}
	host, err := NewNodeExecutor(deps)
	if err != nil {
		t.Fatal(err)
	}
	_ = host.Execute(context.Background(), input)
	if len(told) == 0 || slices.Contains(told, "") {
		t.Fatalf("the job's processes were told %q", told)
	}
}

func TestEveryOwnerProcessIsToldTheCodeName(t *testing.T) {
	input, st, deps, process := evaluationFixture(t)
	var spec runspec.Spec
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	spec.Resolved.Code = &runspec.CodeName{Name: "source-name", Measure: "a/b/c/d"}
	var err error
	if input.Accepted.Spec, err = json.Marshal(spec); err != nil {
		t.Fatal(err)
	}
	st.accepted = &input.Accepted
	process.answer = func(_ context.Context, r nodewire.Request) (any, error) {
		if r.Op == nodewire.OpEval {
			return nodewire.EvalResult{Value: json.RawMessage(`{"jobs":[]}`)}, nil
		}
		return nil, nil
	}
	var told []string
	start := deps.Start
	deps.Start = func(ctx context.Context, in EvaluationInput) (ExecutorProcess, error) {
		told = append(told, in.RouteBinding.CodeName)
		return start(ctx, in)
	}
	host, err := newOwnerEvaluator(deps)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, failure, err := host.evaluateExpansion(t.Context(), input); err != nil || failure != nil {
		t.Fatalf("failure = %+v, error = %v", failure, err)
	}
	if !slices.Equal(told, []string{"source-name"}) {
		t.Fatalf("the owner's process was told %q", told)
	}
}

func TestRetryOfANamedRunKeepsItsNameAndRefusesAnotherProgram(t *testing.T) {
	sealed := &runspec.CodeName{Name: "source-name", Measure: "a/b/c/d"}
	request, err := runspec.SealRequest(runspec.Request{
		Version: 1, Team: "a", Pipeline: "ci", Mode: runspec.IntakeExecute, Dispatch: runspec.DispatchHost,
		Git: runspec.Git{Repository: runspec.Repository{Key: "gh:1"}, SHA: strings.Repeat("1", 40)}, Source: runspec.Source{Ref: strings.Repeat("1", 40)},
	}, runspec.IntakeFacts{RunID: "source"})
	if err != nil {
		t.Fatal(err)
	}
	plan := json.RawMessage(`{"jobs":[]}`)
	source, err := runspec.SealSpec(runspec.SealInput{Request: request, Plan: plan, Resolved: runspec.Resolved{Code: sealed, Args: map[string]string{}, SecretArgs: []string{}, Guards: runspec.Guards{Passed: true}}})
	if err != nil {
		t.Fatal(err)
	}
	retry, err := runspec.CarryRetry(runspec.RetryInput{Request: request, Plan: plan, SourceRunID: "source", Spec: runspec.Optional[runspec.Spec]{Set: true, Value: source}})
	if err != nil {
		t.Fatal(err)
	}
	for label, measure := range map[string]string{"same program": codeTestMeasure, "another program": `{"measure":"a/b/c/e"}`} {
		t.Run(label, func(t *testing.T) {
			input, s, deps, processes := namedJob(t, retry.Spec.Value.Resolved.Code, label == "another program")
			input.Entry.Code = json.RawMessage(measure)
			var named []string
			start := deps.Start
			deps.Start = func(ctx context.Context, in NodeInput, progress ExecutorActivity) (ExecutorProcess, error) {
				if in.RouteBinding.CodeName != "" {
					named = append(named, in.RouteBinding.CodeName)
				}
				return start(ctx, in, progress)
			}
			host, err := NewNodeExecutor(deps)
			if err != nil {
				t.Fatal(err)
			}
			err = host.Execute(context.Background(), input)
			if label == "another program" {
				requireRefusedJob(t, err, s, processes)
				return
			}
			if err != nil || len(named) == 0 || named[0] != sealed.Name {
				t.Fatalf("the job's processes were told %q, %v", named, err)
			}
		})
	}
}
