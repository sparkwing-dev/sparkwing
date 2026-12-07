package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func (r *MaskRegistry) initialize(request runspec.SealedRequest, resolved *runspec.Resolved, plan *nodewire.PlanDoc, nodes []runstate.NodeRow, declarations *runspec.CheckoutDeclarations) error {
	if r == nil {
		return nil
	}
	inputs := runspec.Resolved{Args: request.Request.RequestedArgs}
	if resolved != nil {
		inputs = *resolved
	}
	projection, err := runspec.BuildSecretRegistration(request.Request, inputs)
	if err != nil {
		return err
	}
	for _, value := range projection.Values {
		if err := r.registerValue(value); err != nil {
			return err
		}
	}
	if plan == nil {
		return nil
	}
	namespace := *plan
	namespace.Jobs = append([]nodewire.JobSpec{}, plan.Jobs...)
	for _, row := range nodes {
		var job nodewire.JobSpec
		if len(row.Spec) == 0 || json.Unmarshal(row.Spec, &job) != nil || runspec.NodeID(job.ID) != row.Ref.NodeID {
			return errors.New("persisted mask namespace has an invalid job")
		}
		namespace.Jobs = append(namespace.Jobs, job)
	}
	// The snapshot and seal supply accepted topology, never fresh declarations.
	execution := inputs.Settings
	execution.Jobs = maps.Clone(execution.Jobs)
	if len(nodes) > 0 && execution.Jobs == nil {
		execution.Jobs = map[string]runspec.JobExecutionSettings{}
	}
	for _, row := range nodes {
		execution.Jobs[string(row.Ref.NodeID)] = row.Execution
	}
	return r.accept(namespace, func() error { return nil }, r.replayMasks, declarations, &execution)
}

func (r *MaskRegistry) initializeSeal(accepted AcceptedRun) error {
	var spec runspec.Spec
	if json.Unmarshal(accepted.Spec, &spec) != nil {
		return errors.New("mask initialization requires an accepted seal")
	}
	if err := runspec.CheckMaskingSeal(spec); err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	projection, err := runspec.BuildSecretRegistration(spec.Request.Request, spec.Resolved)
	if err != nil {
		return err
	}
	if !slices.Equal(projection.Values, spec.Resolved.SecretRegistration.Values) {
		return errors.New("accepted masking projection differs from its sealed inputs")
	}
	return r.initialize(spec.Request, &spec.Resolved, nil, nil, nil)
}

func (r *MaskRegistry) initializeAccepted(ctx context.Context, state EvaluationStore, accepted AcceptedRun) error {
	if r == nil {
		return nil
	}
	if err := r.initializeSeal(accepted); err != nil {
		return err
	}
	snapshot, err := state.ReadSnapshot(ctx, accepted.RunID)
	if err != nil {
		return err
	}
	return r.initializeAcceptedSnapshot(snapshot, accepted)
}

func (r *MaskRegistry) initializeAcceptedSnapshot(snapshot store.RunSnapshot, accepted AcceptedRun) error {
	if r == nil {
		return nil
	}
	if err := r.initializeSeal(accepted); err != nil {
		return err
	}
	persisted, err := ownerAccepted(snapshot.Run)
	if err != nil {
		return err
	}
	persisted.JobSeal = accepted.JobSeal
	persistedHash, err := runspec.CanonicalHash(persisted)
	if err != nil {
		return err
	}
	acceptedHash, err := runspec.CanonicalHash(accepted)
	if err != nil {
		return err
	}
	if persistedHash != acceptedHash {
		return errors.New("mask initialization differs from persisted acceptance")
	}
	if accepted.JobSeal != nil {
		return r.initializeCompactNamespace(snapshot, accepted)
	}
	return r.initializeSnapshot(snapshot, persisted)
}

func (r *MaskRegistry) initializeSnapshot(snapshot store.RunSnapshot, accepted AcceptedRun) error {
	if r == nil {
		return nil
	}
	if err := r.initializeSeal(accepted); err != nil {
		return err
	}
	for _, expansion := range snapshot.Expansions {
		for _, value := range expansion.Registration.Values {
			if err := r.registerValue(value); err != nil {
				return err
			}
		}
	}
	return r.initialize(snapshot.Run.Spec.Request, &snapshot.Run.Spec.Resolved, &accepted.Plan, snapshot.Nodes, &snapshot.Run.Spec.Declarations)
}

func (r *MaskRegistry) initializeCompactNamespace(snapshot store.RunSnapshot, accepted AcceptedRun) error {
	if len(snapshot.Expansions) != 0 || len(accepted.Plan.Jobs) != 1 {
		return errors.New("compact award has an unexpected masking namespace")
	}
	if err := runspec.VerifyHostedJobSeal(accepted.RunID, accepted.Plan.Jobs[0].ID, accepted.JobSeal.Root, *snapshot.Run.Spec, accepted.Plan, *accepted.JobSeal); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range accepted.JobSeal.Identifiers {
		if err := nodeproto.ValidateIdentifierSecret(id, "accepted plan", r.replayMasks); err != nil {
			return err
		}
	}
	for _, id := range accepted.JobSeal.Identifiers {
		r.identifiers[id] = "accepted plan"
	}
	return nil
}
