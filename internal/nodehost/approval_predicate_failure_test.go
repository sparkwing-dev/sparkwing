package nodehost

import (
	"context"
	"testing"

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
