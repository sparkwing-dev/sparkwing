package nodehost

import (
	"encoding/json"
	"reflect"
	"slices"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// NewNodeInput constructs execution from an authenticated row, selected engine and granted runner.
func NewNodeInput(accepted AcceptedRun, row runstate.NodeRow, selected engine.Resolved, granted nodewire.RunnerIdentity) (NodeInput, error) {
	var spec runspec.Spec
	if accepted.RunID == "" || accepted.SpecHash == "" || accepted.PlanHash == "" || json.Unmarshal(accepted.Spec, &spec) != nil || string(spec.Hash) != accepted.SpecHash || string(spec.PlanHash) != accepted.PlanHash {
		return NodeInput{}, executorError(hosterr.SpecDrift, "execution requires the accepted run seal")
	}
	if selected.Identity.Version == "" || selected.Identity.ManifestDigest == "" || selected.Identity.Pin.SDK == "" || selected.Identity.Pin.Version == "" || selected.Identity != spec.Resolved.Engine {
		return NodeInput{}, executorError(hosterr.SpecDrift, "execution engine differs from the accepted release")
	}
	if granted.Name == "" || granted.Type == "" || granted.Labels == nil {
		return NodeInput{}, executorError(hosterr.SpecDrift, "execution requires the granted runner identity")
	}
	if row.Ref.RunID != runspec.RunID(accepted.RunID) || row.Ref.NodeID == "" || row.ClaimedBy == "" || row.CapabilityPrefix == "" || row.Generation < 1 || row.Attempt < 0 {
		return NodeInput{}, executorError(hosterr.LockHeld, "execution requires a persisted job award")
	}
	if row.Status != runstate.StatusPending || row.Outcome != "" {
		return NodeInput{}, executorError(hosterr.IllegalTransition, "execution requires a claimed, unstarted job")
	}
	if row.SpecHash == "" {
		return NodeInput{}, executorError(hosterr.SpecDrift, "execution requires the persisted job hash")
	}
	if accepted.JobSeal != nil {
		if err := runspec.VerifyHostedJobSeal(accepted.RunID, string(row.Ref.NodeID), accepted.JobSeal.Root, spec, accepted.Plan, *accepted.JobSeal); err != nil {
			return NodeInput{}, executorError(hosterr.PlanDrift, err.Error())
		}
		digest, err := runspec.CanonicalHash(accepted.Plan.Jobs[0])
		if err != nil || string(digest) != row.SpecHash {
			return NodeInput{}, executorError(hosterr.PlanDrift, "persisted job differs from its compact job seal")
		}
	}
	if execution, ok := spec.Resolved.Settings.Jobs[string(row.Ref.NodeID)]; ok && !reflect.DeepEqual(execution, row.Execution) {
		return NodeInput{}, executorError(hosterr.SpecDrift, "job settings differ from the accepted run")
	}
	granted.Labels = slices.Clone(granted.Labels)
	return NodeInput{
		Accepted: accepted, NodeID: string(row.Ref.NodeID), Engine: selected, GrantedRunner: granted,
		Generation: row.Generation, Attempt: row.Attempt, SpecHash: row.SpecHash, Execution: row.Execution,
		Authority:    ClaimAuthority{Holder: row.ClaimedBy, CapabilityPrefix: row.CapabilityPrefix},
		RouteBinding: nodewire.ProcessBinding{RunID: accepted.RunID, JobID: string(row.Ref.NodeID)},

		earlyProbes: earlyProbes(spec, row.Spec),
	}, nil
}

func earlyProbes(spec runspec.Spec, declaration json.RawMessage) *probePool {
	var job nodewire.JobSpec
	switch {
	case json.Unmarshal(declaration, &job) != nil:
		return nil
	case len(job.Closures.SkipIf) > 0:
		return processPredicateProbes
	case job.Memo != nil && !spec.Resolved.Settings.Options.NoMemo.Value:
		return processMemoProbes
	}
	return nil
}
