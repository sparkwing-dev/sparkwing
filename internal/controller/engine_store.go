package controller

import (
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func reconcileSourceForStore(source controllerwire.ReuseSource) runstate.MaterializeSource {
	result := runstate.MaterializeSource{Kind: runstate.SourcePolicy(source.Policy), Source: source.Attempt}
	if source.Result != nil {
		result.Result = &runstate.MaterializedResultSource{Ref: runspec.NodeRef{RunID: runspec.RunID(source.Result.RunID), NodeID: runspec.NodeID(source.Result.JobID)}, StateSeq: source.Result.StateSeq}
	}
	return result
}

func engineReuseSource(source runstate.MaterializeSource) controllerwire.ReuseSource {
	result := controllerwire.ReuseSource{Policy: string(source.Kind), Attempt: source.Source}
	if source.Result != nil {
		result.Result = &controllerwire.MaterializedResultSource{RunID: string(source.Result.Ref.RunID), JobID: string(source.Result.Ref.NodeID), StateSeq: source.Result.StateSeq}
	}
	return result
}

func engineReconciledClaim(c capability.Capability, result runstate.ReconciledNode, run store.ClaimRunDocuments) *controllerwire.ClaimedUnit {
	claim := &controllerwire.ClaimedUnit{Unit: c.Unit, Purpose: c.Purpose, Delivery: c.Delivery, UnitID: c.UnitID, RunID: string(result.Node.Ref.RunID), JobID: string(result.Node.Ref.NodeID), Binding: c.Binding, Capability: string(result.Bearer), Request: run.Request, Execution: &result.Node.Execution, LeaseExpiresAt: result.Claim.LeaseExpiresAt, OwnerDeadline: c.Binding.Deadline, Runner: nodewire.RunnerIdentity{Name: result.Claim.Holder, Labels: []string{}}}
	if c.Billing != nil {
		claim.Runner.Type = c.Billing.ExecutorClass
	}
	if run.Spec != nil {
		accepted := controllerwire.PlanAccepted{Spec: *run.Spec, Plan: run.Plan, PlanHash: runspec.Hash(run.PlanHash)}
		if c.Delivery == capability.DeliveryDirect && c.Unit == capability.UnitNode {
			accepted.AcceptedGeneration = run.AcceptedGeneration
		}
		claim.Accepted = &accepted
		claim.Engine = &run.Spec.Resolved.Engine
	}
	return claim
}
