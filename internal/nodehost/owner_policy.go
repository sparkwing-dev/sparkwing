package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// approvalSkipIf evaluates an approval-only guard; executable jobs evaluate under their award.
func (h *OwnerEvaluator) approvalSkipIf(ctx context.Context, input EvaluationInput) (skipEvaluation, error) {
	spec, row, job, err := h.accepted(ctx, input)
	if err == nil && (job.Approval == nil || row.Status != runstate.StatusPending || row.ReadyAt != nil || row.ClaimedBy != "" || row.Outcome != "") {
		err = executorError(hosterr.IllegalTransition, "owner guard requires an unreleased approval")
	}
	if err != nil {
		return skipEvaluation{}, h.policyError(ctx, err, false)
	}
	predicateStarted := false
	evaluator := predicateEvaluator{code: &h.sdkCode, childContext: h.deps.ChildContext, process: func(ctx context.Context, evaluate func(*executorSession, NodeInput) error) error {
		predicateStarted = false
		return h.evaluateProcess(ctx, input, spec, func(session *executorSession, code NodeInput) error {
			predicateStarted = true
			return evaluate(session, code)
		})
	}}
	result, err := evaluator.skipIf(ctx, job)
	return result, h.policyError(ctx, err, predicateStarted)
}

func (h *OwnerEvaluator) policyError(ctx context.Context, err error, predicateStarted bool) error {
	cause := context.Cause(ctx)
	if err == nil {
		return maskHostError(cause, h.deps.Masker)
	}
	code := evaluationCode(err, predicateStarted)
	if predicateStarted && !authorityLost(code) {
		code = apierr.SDKError
	}
	return maskHostError(errors.Join(cause, &apierr.Error{Code: code, Message: boundedNodeErrText(h.deps.Masker.Mask(err.Error()))}), h.deps.Masker)
}

func evaluationCode(err error, codeRan bool) apierr.Code {
	var structured *apierr.Error
	switch {
	case errors.As(err, &structured):
		return structured.Code
	case codeRan:
		return apierr.SDKError
	case errors.Is(err, blob.ErrIntegrity):
		return hosterr.IntegrityFailure
	case errors.Is(err, blob.ErrNotFound), errors.Is(err, blob.ErrDigestNotReadable):
		return hosterr.BlobMissing
	default:
		return hosterr.Internal
	}
}

func authorityLost(code apierr.Code) bool {
	return code == hosterr.Forbidden || code == hosterr.Unauthenticated || code == hosterr.LockHeld
}

func evaluationUndecided(code apierr.Code) bool {
	return authorityLost(code) || code == hosterr.RateLimited || code == hosterr.DeadlineExceeded || hosterr.Status(code) >= http.StatusInternalServerError
}

func (h *OwnerEvaluator) skipLayer(ctx context.Context, input EvaluationInput, row runstate.NodeRow, log func(context.Context, string, string, nodewire.FrameLog) error) (ownerLayerResult, error) {
	var job nodewire.JobSpec
	if err := json.Unmarshal(row.Spec, &job); err != nil {
		return ownerLayerResult{}, err
	}
	if job.Approval == nil {
		return ownerLayerResult{}, nil
	}
	result, err := h.approvalSkipIf(ctx, input)
	if err != nil {
		var refusal *apierr.Error
		if context.Cause(ctx) != nil {
			return ownerLayerResult{}, err
		}
		if errors.As(err, &refusal) && evaluationUndecided(refusal.Code) {
			return ownerLayerResult{}, errors.Join(err, log(ctx, input.Accepted.RunID, input.NodeID, nodewire.FrameLog{
				Level: "warn", Message: fmt.Sprintf("the SkipIf check of %s did not start and will be tried again: %s", input.NodeID, refusal.Message),
			}))
		}
		return ownerLayerResult{Transition: store.OwnerPolicyNode{Outcome: runstate.NodeFailed, OwnerPolicy: &runstate.OwnerPolicyResult{Kind: runstate.PolicyApprovalFail, Generation: row.Generation}, Result: &runstate.NodeResult{Outcome: runstate.NodeFailed, Reason: string(apierr.SDKError), MaskedError: boundedNodeErrText(h.deps.Masker.Mask(err.Error()))}}}, nil
	}
	for _, index := range result.TimedOut {
		err := log(ctx, input.Accepted.RunID, input.NodeID, nodewire.FrameLog{
			Level: "warn", Message: "SkipIf predicate exceeded its budget; continuing without skipping",
			Attrs: json.RawMessage(fmt.Sprintf(`{"predicate":%d}`, index)),
		})
		if err != nil {
			return ownerLayerResult{}, err
		}
	}
	if !result.Skip {
		return ownerLayerResult{}, nil
	}
	return ownerLayerResult{Transition: store.OwnerPolicyNode{OwnerPolicy: &runstate.OwnerPolicyResult{Kind: runstate.PolicyApprovalBypass, Generation: row.Generation}, Result: &runstate.NodeResult{Outcome: runstate.NodeSkipped, Reason: "skip_if"}, Outcome: runstate.NodeSkipped}}, nil
}
