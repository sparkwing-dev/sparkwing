package nodehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type unreadableSnapshotStore struct {
	*executorStore
	err error
}

func (s *unreadableSnapshotStore) ReadSnapshot(ctx context.Context, runID string) (store.RunSnapshot, error) {
	if s.err != nil {
		return store.RunSnapshot{}, s.err
	}
	return s.executorStore.ReadSnapshot(ctx, runID)
}

func evaluationFixture(t *testing.T) (EvaluationInput, *executorStore, evaluationDependencies, *executorProcess) {
	t.Helper()
	input, st, exec, _ := executorFixture(t)
	job := input.Accepted.Plan.Jobs[0]
	job.Closures.Generate = []string{"first", "empty", "last"}
	input.Accepted.Plan.Jobs[0] = job
	hash, _ := runspec.CanonicalHash(input.Accepted.Plan)
	input.Accepted.PlanHash = string(hash)
	var spec map[string]any
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	spec["plan_hash"] = hash
	input.Accepted.Spec, _ = json.Marshal(spec)
	st.row.Spec, _ = json.Marshal(job)
	hash, _ = runspec.CanonicalHash(job)
	st.row.SpecHash = string(hash)
	st.accepted = &input.Accepted
	st.row.Status, st.row.Outcome, st.row.Expansion = runstate.StatusDone, runstate.NodeSuccess, runstate.ExpansionExpected
	st.row.ClaimedBy, st.row.CapabilityPrefix = "", ""
	p := &executorProcess{plan: input.Accepted.Plan}
	in := EvaluationInput{Engine: input.Engine, Accepted: input.Accepted, NodeID: input.NodeID, Generation: int64(input.Generation), SpecHash: string(hash), Entry: input.Entry, GrantedRunner: input.GrantedRunner, RouteBinding: input.RouteBinding}
	deps := evaluationDependencies{
		Store: st, Start: func(context.Context, EvaluationInput) (ExecutorProcess, error) { return p, nil }, EnsureEngine: exec.EnsureEngine, ChildContext: exec.ChildContext, Masker: testMasker("private"), ReadOutput: func(_ context.Context, ref runspec.NodeRef, generation int64) (json.RawMessage, error) {
			if ref != st.row.Ref || runspec.ClaimGeneration(generation) != st.row.Generation {
				t.Fatal("read output without source fence")
			}
			return json.RawMessage(`{"count":2}`), nil
		}, Validation: nodeproto.ValidationContext{
			Placement: nodeproto.PlacementLocal,
			Secrets:   noV2Secrets{},
		},
	}
	return in, st, deps, p
}

func TestOwnerEvaluationCombinesAllGenerators(t *testing.T) {
	for _, outcome := range []runstate.NodeState{runstate.NodeSuccess, runstate.NodeMemoized} {
		t.Run(string(outcome), func(t *testing.T) {
			in, st, deps, p := evaluationFixture(t)
			st.row.Outcome = outcome
			p.answer = func(_ context.Context, r nodewire.Request) (any, error) {
				if r.Op != nodewire.OpEval {
					return nil, nil
				}
				if string(r.Input) != `{"count":2}` || r.Job != "" || r.Attempt != 0 {
					t.Fatalf("eval = %+v", r)
				}
				jobs := []nodewire.JobSpec{}
				if r.Closure != "empty" {
					jobs = append(jobs, nodewire.JobSpec{ID: r.Closure, Groups: []string{r.Closure}, Steps: []nodewire.StepSpec{{ID: "body"}}})
				}
				raw, _ := json.Marshal(nodewire.PlanDoc{Jobs: jobs})
				return nodewire.EvalResult{Value: raw}, nil
			}
			h, err := newOwnerEvaluator(deps)
			if err != nil {
				t.Fatal(err)
			}
			body, _, failure, err := h.evaluateExpansion(t.Context(), in)
			if err != nil || failure != nil {
				t.Fatalf("failure = %+v, error = %v", failure, err)
			}
			var plan nodewire.PlanDoc
			if err := json.Unmarshal(body, &plan); err != nil {
				t.Fatal(err)
			}
			if len(plan.Jobs) != 2 || plan.Jobs[0].ID != "first" || plan.Jobs[1].ID != "last" {
				t.Fatalf("plan = %+v", plan)
			}
			if p.closed != 1 || p.cleaned != 1 || len(st.changes) != 0 {
				t.Fatalf("cleanup = %d/%d, writes = %v", p.closed, p.cleaned, st.changes)
			}
			var ops []nodewire.Op
			for _, r := range p.requests {
				ops = append(ops, r.Op)
			}
			if !reflect.DeepEqual(ops, []nodewire.Op{nodewire.OpHello, nodewire.OpPlan, nodewire.OpEval, nodewire.OpEval, nodewire.OpEval}) {
				t.Fatalf("operations = %v", ops)
			}
		})
	}
}

func TestOwnerEvaluationEmptyExpansionIsExplicit(t *testing.T) {
	in, _, deps, p := evaluationFixture(t)
	p.answer = func(_ context.Context, r nodewire.Request) (any, error) {
		if r.Op == nodewire.OpEval {
			return nodewire.EvalResult{Value: json.RawMessage(`{"jobs":[]}`)}, nil
		}
		return nil, nil
	}
	h, _ := newOwnerEvaluator(deps)
	body, _, failure, err := h.evaluateExpansion(t.Context(), in)
	if err != nil || failure != nil || string(body) != `{"jobs":[]}` {
		t.Fatalf("body = %s, failure = %+v, error = %v", body, failure, err)
	}
}

func TestOwnerEvaluationRefusesFreshIdentifierAfterIssuance(t *testing.T) {
	in, _, deps, process := evaluationFixture(t)
	deps.Masks = NewMaskRegistry(deps.Masker)
	deps.Validation = nodeproto.ValidationContext{Placement: nodeproto.PlacementLocal, Secrets: deps.Masks.replayMasks}
	processes, lookup, delegation, services := nativeProcessesFixture(t)
	processes.Masks = deps.Masks
	parent := processes.Authorities.deps.Parent.(*processParent)
	parent.snapshot.Authorities[0].Principal.Capability.Binding.NodeID = in.NodeID
	parent.snapshot.Binding.Current.NodeID = in.NodeID
	delegation.Binding.NodeID, services.Job.ID = in.NodeID, in.NodeID
	services.OIDC = func(context.Context, capability.Authorized, string) (ProcessOIDCToken, error) {
		return ProcessOIDCToken{Token: "build", ExpiresAt: *delegation.ExpiresAt}, nil
	}
	var bound *ProcessServices
	generatedID := "new-build"
	deps.Bind = func(ctx context.Context, _ EvaluationInput) (ProcessGrant, error) {
		grant, err := processes.Delegate(ctx, lookup, delegation, services)
		if err == nil {
			bound, err = processes.Authorities.processServices(ctx, grant.Binding)
		}
		return grant, err
	}
	process.answer = func(_ context.Context, request nodewire.Request) (any, error) {
		if request.Op != nodewire.OpEval {
			return nil, nil
		}
		if _, err := bound.oidc(httptest.NewRequest(http.MethodPost, "/node/v1/oidc-token", strings.NewReader(`{"audience":"deploy"}`)), capability.Authorized{}); err != nil {
			t.Fatal(err)
		}
		jobs := []nodewire.JobSpec{}
		if request.Closure == "first" {
			jobs = append(jobs, nodewire.JobSpec{ID: generatedID, Groups: []string{"first"}, Steps: []nodewire.StepSpec{{ID: "run"}}})
		}
		raw, _ := json.Marshal(nodewire.PlanDoc{Jobs: jobs})
		return nodewire.EvalResult{Value: raw}, nil
	}
	host, err := newOwnerEvaluator(deps)
	if err != nil {
		t.Fatal(err)
	}
	body, _, failure, err := host.evaluateExpansion(t.Context(), in)
	if err != nil || failure == nil || failure.Code != hosterr.SecretInIdentifier || len(body) != 0 {
		t.Fatalf("fresh expansion = %s, failure = %+v, error = %v", body, failure, err)
	}
	generatedID = "unrelated-job"
	body, _, failure, err = host.evaluateExpansion(t.Context(), in)
	if err != nil || failure != nil || len(body) == 0 {
		t.Fatalf("issued credential invalidated accepted topology: body=%s failure=%+v error=%v", body, failure, err)
	}
}

func TestOwnerEvaluationReturnsOutagesInsteadOfAGeneratorFailure(t *testing.T) {
	outage := errors.New("connection refused")
	for name, setup := range map[string]func(*evaluationDependencies, *executorStore){
		"result storage": func(d *evaluationDependencies, _ *executorStore) {
			d.ReadOutput = func(context.Context, runspec.NodeRef, int64) (json.RawMessage, error) { return nil, outage }
		},
		"process start": func(d *evaluationDependencies, _ *executorStore) {
			d.Start = func(context.Context, EvaluationInput) (ExecutorProcess, error) { return nil, outage }
		},
		"run snapshot after the process started": func(d *evaluationDependencies, st *executorStore) {
			broken := &unreadableSnapshotStore{executorStore: st}
			start := d.Start
			d.Store, d.Start = broken, func(ctx context.Context, input EvaluationInput) (ExecutorProcess, error) {
				broken.err = outage
				return start(ctx, input)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			in, st, deps, _ := evaluationFixture(t)
			setup(&deps, st)
			h, err := newOwnerEvaluator(deps)
			if err != nil {
				t.Fatal(err)
			}
			body, _, failure, err := h.evaluateExpansion(t.Context(), in)
			if err == nil || !strings.Contains(err.Error(), outage.Error()) || failure != nil || len(body) != 0 {
				t.Fatalf("outage = body %s, failure %+v, error %v; want the error and no generator failure", body, failure, err)
			}
		})
	}
}

func TestOwnerEvaluationTimeoutBlamesTheGeneratorOnlyOnceItStarted(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(fmt.Sprintf("started=%t", started), func(t *testing.T) {
			in, _, deps, p := evaluationFixture(t)
			var expire context.CancelCauseFunc
			deps.ChildContext = func(ctx context.Context, _, _ time.Duration) (context.Context, context.CancelFunc, error) {
				bounded, cancel := context.WithCancelCause(ctx)
				expire = cancel
				return bounded, func() { cancel(nil) }, nil
			}
			if started {
				p.answer = func(ctx context.Context, r nodewire.Request) (any, error) {
					if r.Op == nodewire.OpEval {
						expire(context.DeadlineExceeded)
						return nil, context.Cause(ctx)
					}
					return nil, nil
				}
			} else {
				deps.ReadOutput = func(ctx context.Context, _ runspec.NodeRef, _ int64) (json.RawMessage, error) {
					expire(context.DeadlineExceeded)
					return nil, context.Cause(ctx)
				}
			}
			h, err := newOwnerEvaluator(deps)
			if err != nil {
				t.Fatal(err)
			}
			_, _, failure, err := h.evaluateExpansion(t.Context(), in)
			if started && (err != nil || failure == nil || failure.Code != hosterr.DeadlineExceeded) {
				t.Errorf("timed out generator = %+v, %v, want a deadline failure", failure, err)
			}
			if !started && (!errors.Is(err, context.DeadlineExceeded) || failure != nil) {
				t.Errorf("timeout before the generator = %+v, %v, want the error and no failure", failure, err)
			}
		})
	}
}

func TestOwnerEvaluationFailuresNeverReturnPartialTopology(t *testing.T) {
	for _, mode := range []string{"sdk", "shape", "validator", "drift", "output", "close", "cleanup"} {
		t.Run(mode, func(t *testing.T) {
			in, _, deps, p := evaluationFixture(t)
			cause := &apierr.Error{Code: apierr.SDKError, Message: "private evaluation failed"}
			p.answer = func(_ context.Context, r nodewire.Request) (any, error) {
				if r.Op != nodewire.OpEval {
					return nil, nil
				}
				if mode == "sdk" && r.Closure == "last" {
					return nodewire.EvalResult{Error: cause}, nil
				}
				if mode == "validator" {
					return nodewire.EvalResult{Value: json.RawMessage(`{"jobs":[{"id":"child","groups":["first"],"steps":[]}]}`)}, nil
				}
				if mode == "shape" {
					return nodewire.EvalResult{Value: json.RawMessage(`[]`)}, nil
				}
				return nodewire.EvalResult{Value: json.RawMessage(`{"jobs":[]}`)}, nil
			}
			switch mode {
			case "drift":
				p.plan.Jobs = []nodewire.JobSpec{{ID: "changed", Steps: []nodewire.StepSpec{{ID: "body"}}}}
			case "output":
				deps.ReadOutput = func(context.Context, runspec.NodeRef, int64) (json.RawMessage, error) { return nil, cause }
			case "close":
				p.closeErr = cause
			case "cleanup":
				p.cleanupErr = cause
			}
			h, _ := newOwnerEvaluator(deps)
			body, _, failure, err := h.evaluateExpansion(t.Context(), in)
			if err != nil || len(body) != 0 || failure == nil || strings.Contains(failure.MaskedError, "private") {
				t.Fatalf("body = %s, failure = %+v, error = %v", body, failure, err)
			}
			if mode == "drift" && failure.Code != hosterr.PlanDrift {
				t.Fatalf("failure = %+v", failure)
			}
			if mode != "output" && (p.closed != 1 || p.cleaned != 1) {
				t.Fatal("unjoined process")
			}
		})
	}
}

func TestOwnerEvaluationAuthorityLossDoesNotResolveBarrier(t *testing.T) {
	for _, cause := range []error{context.Canceled, lease.ErrLeaseLost, lease.ErrSilent, &lease.CancelError{Reason: "cancel_requested"}} {
		in, _, deps, p := evaluationFixture(t)
		ctx, cancel := context.WithCancelCause(t.Context())
		p.answer = func(_ context.Context, r nodewire.Request) (any, error) {
			if r.Op == nodewire.OpEval {
				cancel(cause)
				return nil, cause
			}
			return nil, nil
		}
		h, _ := newOwnerEvaluator(deps)
		body, _, failure, err := h.evaluateExpansion(ctx, in)
		if !errors.Is(err, cause) || failure != nil || len(body) != 0 {
			t.Fatalf("body = %s, failure = %+v, error = %v", body, failure, err)
		}
		if p.closed != 1 || p.cleaned != 1 {
			t.Fatal("unjoined cancelled evaluator")
		}
	}
}

func TestOwnerEvaluationRequiresCurrentSuccessfulSource(t *testing.T) {
	for _, mode := range []string{"generation", "failed", "live", "accepted", "cancelled", "binding", "hash"} {
		t.Run(mode, func(t *testing.T) {
			in, st, deps, p := evaluationFixture(t)
			switch mode {
			case "generation":
				in.Generation++
			case "failed":
				st.row.Outcome = runstate.NodeFailed
			case "live":
				st.row.Status = runstate.StatusRunning
			case "accepted":
				st.row.Expansion = runstate.ExpansionAccepted
			case "cancelled":
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				h, _ := newOwnerEvaluator(deps)
				_, _, _, err := h.evaluateExpansion(ctx, in)
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			case "binding":
				in.RouteBinding.JobID = "other"
			case "hash":
				in.SpecHash = "wrong"
			}
			h, _ := newOwnerEvaluator(deps)
			body, _, failure, err := h.evaluateExpansion(t.Context(), in)
			if err == nil || len(body) != 0 || failure != nil {
				t.Fatalf("body = %s, failure = %+v, error = %v", body, failure, err)
			}
			if len(p.requests) > 0 {
				t.Fatal("invalid source started SDK")
			}
		})
	}
}

func TestOwnerEvaluationCannotAttributeJobsToAnotherGenerator(t *testing.T) {
	in, _, deps, p := evaluationFixture(t)
	p.answer = func(_ context.Context, r nodewire.Request) (any, error) {
		if r.Op == nodewire.OpEval {
			return nodewire.EvalResult{Value: json.RawMessage(`{"jobs":[{"id":"child","groups":["last"]}]}`)}, nil
		}
		return nil, nil
	}
	h, _ := newOwnerEvaluator(deps)
	body, _, failure, err := h.evaluateExpansion(t.Context(), in)
	if err != nil || len(body) != 0 || failure == nil || failure.Code != apierr.PlanInvalid {
		t.Fatalf("body = %s, failure = %+v, error = %v", body, failure, err)
	}
}

func TestOwnerEvaluationRejectsUnknownFieldsInCombinedBody(t *testing.T) {
	in, _, deps, p := evaluationFixture(t)
	p.answer = func(_ context.Context, r nodewire.Request) (any, error) {
		if r.Op != nodewire.OpEval {
			return nil, nil
		}
		raw := json.RawMessage(`{"jobs":[]}`)
		if r.Closure == "first" {
			raw = json.RawMessage(`{"jobs":[{"id":"child","groups":["first"],"steps":[{"id":"body"}],"unrecognized":true}]}`)
		}
		return nodewire.EvalResult{Value: raw}, nil
	}
	h, _ := newOwnerEvaluator(deps)
	body, _, failure, err := h.evaluateExpansion(t.Context(), in)
	if err != nil || len(body) != 0 || failure == nil || failure.Code != apierr.PlanInvalid || failure.MaskedError != generatorFailureMessage {
		t.Fatalf("body = %s, failure = %+v, error = %v", body, failure, err)
	}
}

func TestOwnerEvaluationReconstructsNestedGeneratorSource(t *testing.T) {
	in, st, deps, p := evaluationFixture(t)
	source := in.Accepted.Plan.Jobs[0]
	root := nodewire.JobSpec{ID: "root", Closures: nodewire.ClosureSpec{Generate: []string{"ancestor"}}, Steps: []nodewire.StepSpec{{ID: "body"}}}
	source.Groups = []string{"ancestor"}
	st.row.Spec, _ = json.Marshal(source)
	hash, _ := runspec.CanonicalHash(source)
	st.row.SpecHash, in.SpecHash = string(hash), string(hash)
	in.Accepted.Plan = nodewire.PlanDoc{Jobs: []nodewire.JobSpec{root}}
	p.plan = in.Accepted.Plan
	hash, _ = runspec.CanonicalHash(in.Accepted.Plan)
	in.Accepted.PlanHash = string(hash)
	var spec map[string]any
	if err := json.Unmarshal(in.Accepted.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	spec["plan_hash"] = hash
	in.Accepted.Spec, _ = json.Marshal(spec)
	st.accepted = &in.Accepted
	expansion := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{source}}
	hash, _ = runspec.CanonicalHash(expansion)
	raw, _ := json.Marshal(expansion)
	st.expansions = []runstate.AcceptedExpansionRow{{Source: runspec.NodeRef{RunID: "run", NodeID: "root"}, SourceGeneration: 0, Body: raw, BodyHash: string(hash)}}
	rootBody, _ := json.Marshal(root)
	rootHash, _ := runspec.CanonicalHash(root)
	st.nodes = map[string]runstate.NodeRow{"root": {Ref: runspec.NodeRef{RunID: "run", NodeID: "root"}, Status: runstate.StatusDone, Outcome: runstate.NodeSuccess, Spec: rootBody, SpecHash: string(rootHash)}}
	deps.Store = recordedReplayStore{st}
	rootKey := blob.MaterializedRecordKey("a", "run", "root", 0, "gh:1", blob.RefScope{}, "ci", blob.KindOutput)
	sourceKey := blob.MaterializedRecordKey("a", "run", in.NodeID, 0, "gh:1", blob.RefScope{}, "ci", blob.KindOutput)
	row := st.nodes["root"]
	row.OutputRecord = &rootKey
	st.nodes["root"] = row
	st.row.OutputRecord = &sourceKey
	authority := blob.Authority{CapabilityRef: "owner"}
	backend := &scriptedStorage{}
	backend.onLookupRecord = func(_ context.Context, request blob.RecordLookup) (blob.RecordLookupResult, error) {
		if request.Authority != authority {
			t.Fatal("storage authority changed")
		}
		if request.Key != rootKey && request.Key != sourceKey {
			t.Fatalf("unexpected selector: %+v", request.Key)
		}
		return blob.RecordLookupResult{Found: true, Record: blob.Record{Key: request.Key, Digest: blob.Digest(request.Key.Scope.Job)}}, nil
	}
	backend.onGet = func(_ context.Context, request blob.GetRequest) (blob.VerifiedReader, error) {
		value := `{"count":2}`
		if request.Digest == blob.Digest("root") {
			value = `{"root":true}`
		}
		return &outputReader{Reader: bytes.NewReader([]byte(value))}, nil
	}
	in.Storage = StorageBinding{Bytes: backend, Records: backend, Authority: authority}
	deps.ReadOutput = nil
	replayed := 0
	p.answer = func(_ context.Context, r nodewire.Request) (any, error) {
		if r.Op != nodewire.OpEval {
			return nil, nil
		}
		if r.Closure == "ancestor" {
			replayed++
			if r.Job != "" || string(r.Input) != `{"root":true}` {
				t.Fatalf("replay = %+v", r)
			}
			jobs, _ := json.Marshal(nodewire.PlanDoc{Jobs: []nodewire.JobSpec{source}})
			return nodewire.EvalResult{Value: jobs}, nil
		}
		if r.Job != "" || string(r.Input) != `{"count":2}` {
			t.Fatalf("expansion = %+v", r)
		}
		return nodewire.EvalResult{Value: json.RawMessage(`{"jobs":[]}`)}, nil
	}
	h, _ := newOwnerEvaluator(deps)
	body, _, failure, err := h.evaluateExpansion(t.Context(), in)
	if err != nil || failure != nil || string(body) != `{"jobs":[]}` || replayed != 1 || len(st.changes) != 0 {
		t.Fatalf("body = %s, failure = %+v, error = %v, replays = %d", body, failure, err, replayed)
	}
}

func TestOwnerEvaluationUnclaimedMemoSourceKeepsGenerationZero(t *testing.T) {
	in, st, deps, p := evaluationFixture(t)
	in.Generation, st.row.Generation, st.row.Outcome = 0, 0, runstate.NodeMemoized
	p.answer = func(_ context.Context, r nodewire.Request) (any, error) {
		if r.Op == nodewire.OpEval {
			return nodewire.EvalResult{Value: json.RawMessage(`{"jobs":[]}`)}, nil
		}
		return nil, nil
	}
	h, _ := newOwnerEvaluator(deps)
	body, _, failure, err := h.evaluateExpansion(t.Context(), in)
	if err != nil || failure != nil || string(body) != `{"jobs":[]}` {
		t.Fatalf("body = %s, failure = %+v, error = %v", body, failure, err)
	}
}
