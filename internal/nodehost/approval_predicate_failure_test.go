package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestApprovalPredicateFailureQuotingADatabaseMessageFailsTheJob(t *testing.T) {
	in, st, deps, _ := policyFixture(t, func(job *nodewire.JobSpec) {
		job.Approval = &nodewire.ApprovalSpec{}
		job.Steps = nil
		job.Closures.SkipIf = []string{"condition"}
	})
	const message = "query release table: locking protocol (15) (SQLITE_PROTOCOL)"
	start := deps.Start
	deps.Start = func(ctx context.Context, input EvaluationInput) (ExecutorProcess, error) {
		process, err := start(ctx, input)
		process.(*executorProcess).answer = func(_ context.Context, request nodewire.Request) (any, error) {
			if request.Op != nodewire.OpEval {
				return nil, nil
			}
			return nodewire.EvalResult{Error: &apierr.Error{Code: apierr.SDKError, Message: message}}, nil
		}
		return process, err
	}
	evaluator, err := newOwnerEvaluator(deps)
	if err != nil {
		t.Fatal(err)
	}
	result, err := evaluator.skipLayer(t.Context(), in, st.row, func(context.Context, string, string, nodewire.FrameLog) error { return nil })
	if err != nil {
		t.Fatalf("predicate failure ended the evaluation with %v, want a failed approval", err)
	}
	policy, ok := result.Transition.(store.OwnerPolicyNode)
	if !ok || policy.Outcome != runstate.NodeFailed || policy.OwnerPolicy.Kind != runstate.PolicyApprovalFail || policy.Result.MaskedError != message {
		t.Fatalf("transition = %+v, want a failed approval quoting %q", result.Transition, message)
	}
}

type unreadableNodeStore struct {
	*executorStore
	err error
}

func (s unreadableNodeStore) ReadNode(context.Context, runspec.NodeRef) (runstate.NodeRow, error) {
	return runstate.NodeRow{}, s.err
}

func TestApprovalPredicateOutcomeSeparatesOutagesFromVerdicts(t *testing.T) {
	outage := errors.New("connection refused")
	unavailable := &apierr.Error{Code: hosterr.Unavailable, Message: "controller is restarting"}
	for _, tc := range []struct {
		name  string
		setup func(*evaluationDependencies, *executorStore)
		cause string
		want  string
	}{
		{"store read", func(d *evaluationDependencies, st *executorStore) { d.Store = unreadableNodeStore{st, outage} }, outage.Error(), ""},
		{"controller unavailable", func(d *evaluationDependencies, st *executorStore) { d.Store = unreadableNodeStore{st, unavailable} }, unavailable.Message, ""},
		{"engine download", func(d *evaluationDependencies, _ *executorStore) {
			d.EnsureEngine = func(context.Context, engineid.Identity, releaseasset.Target) (engine.Resolved, error) {
				return engine.Resolved{}, outage
			}
		}, outage.Error(), ""},
		{"process start", func(d *evaluationDependencies, _ *executorStore) {
			d.Start = func(context.Context, EvaluationInput) (ExecutorProcess, error) { return nil, outage }
		}, outage.Error(), ""},
		{"engine drift", func(d *evaluationDependencies, _ *executorStore) {
			d.EnsureEngine = func(context.Context, engineid.Identity, releaseasset.Target) (engine.Resolved, error) {
				return engine.Resolved{}, nil
			}
		}, "", "engine resolution changed the sealed release"},
		{"predicate process exits", func(d *evaluationDependencies, _ *executorStore) {
			start := d.Start
			d.Start = func(ctx context.Context, input EvaluationInput) (ExecutorProcess, error) {
				process, err := start(ctx, input)
				process.(*executorProcess).answer = func(_ context.Context, request nodewire.Request) (any, error) {
					if request.Op != nodewire.OpEval {
						return nil, nil
					}
					return nil, &apierr.Error{Code: hosterr.SDKExited, Message: "predicate called os.Exit"}
				}
				return process, err
			}
		}, "", "predicate called os.Exit"},
		{"process closes badly after the verdict", func(d *evaluationDependencies, _ *executorStore) {
			start := d.Start
			d.Start = func(ctx context.Context, input EvaluationInput) (ExecutorProcess, error) {
				process, err := start(ctx, input)
				process.(*executorProcess).answer = func(_ context.Context, request nodewire.Request) (any, error) {
					if request.Op != nodewire.OpEval {
						return nil, nil
					}
					return nodewire.EvalResult{Value: json.RawMessage(`false`)}, nil
				}
				process.(*executorProcess).closeErr = errors.New("exit status 1")
				return process, err
			}
		}, "", "exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, st, deps, _ := policyFixture(t, func(job *nodewire.JobSpec) {
				job.Approval = &nodewire.ApprovalSpec{}
				job.Steps = nil
				job.Closures.SkipIf = []string{"condition"}
			})
			tc.setup(&deps, st)
			evaluator, err := newOwnerEvaluator(deps)
			if err != nil {
				t.Fatal(err)
			}
			var warnings []string
			result, err := evaluator.skipLayer(t.Context(), in, st.row, func(_ context.Context, _, _ string, frame nodewire.FrameLog) error {
				warnings = append(warnings, frame.Level+": "+frame.Message)
				return nil
			})
			policy, failed := result.Transition.(store.OwnerPolicyNode)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), tc.cause) || result.Transition != nil {
					t.Fatalf("outage = %+v, %v; want %q and no approval verdict", result.Transition, err, tc.cause)
				}
				var refusal *apierr.Error
				if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, tc.cause) {
					t.Fatalf("refusal = %+v, want the cause %q", refusal, tc.cause)
				}
				if want := "warn: the SkipIf check of " + in.NodeID + " gave no answer: " + refusal.Message; !slices.Equal(warnings, []string{want}) {
					t.Fatalf("job log = %q, want %q", warnings, want)
				}
				return
			}
			if err != nil || !failed || policy.OwnerPolicy.Kind != runstate.PolicyApprovalFail || !strings.Contains(policy.Result.MaskedError, tc.want) {
				t.Fatalf("verdict = %+v, %v; want a failed approval naming %q", result.Transition, err, tc.want)
			}
		})
	}
}
