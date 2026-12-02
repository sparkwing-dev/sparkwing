package store

import (
	"context"
	"errors"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

// CloudAwardResources reads Cloud's committed allocation or a self-hosted pool's selected size.
func (o *Operator) CloudAwardResources(ctx context.Context, ref capability.AuthorityRef) (*match.Resources, error) {
	tx, err := o.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackOrLog(tx)
	resources, err := cloudAwardResourcesTx(ctx, tx, ref)
	if err != nil {
		return nil, err
	}
	return resources, tx.Commit()
}

func cloudAwardResourcesTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef) (*match.Resources, error) {
	chain, err := authorityChainTx(ctx, tx, ref, false)
	if err != nil {
		return nil, err
	}
	c := chain[0].principal.Capability
	if len(chain) > 1 && launcherClaimant(chain[len(chain)-1].principal.Capability) && !capability.CloudLauncher(chain[len(chain)-1].principal.Capability) {
		unit := UnitRef{Kind: c.Unit, RunID: runspec.RunID(c.Binding.RunID), NodeID: runspec.NodeID(c.Binding.NodeID)}
		selectors, err := awardSelectorsTx(ctx, tx, Team(c.Team), unit)
		if err != nil {
			return nil, err
		}
		profile, err := enrolledClaimProfileTx(ctx, tx, chain)
		if err != nil {
			return nil, err
		}
		size, err := match.CloudSizeForProfile(selectors, profile)
		return &size.Resources, err
	}
	if c.Billing == nil || c.Billing.ExecutorClass != TierCloud {
		return nil, nil
	}
	if !c.Billing.Metered {
		return nil, authorityError(hosterr.IntegrityFailure, "Cloud award has no metered allocation")
	}
	award, err := readBillingAwardTx(ctx, tx, Team(c.Team), c.Billing.ReservationID)
	if errors.Is(err, ErrNotFound) {
		err = authorityError(hosterr.IntegrityFailure, "Cloud award has no billing record")
	}
	if err != nil {
		return nil, err
	}
	generation := c.Binding.Generation
	if c.Binding.Expansion != nil {
		generation = c.Binding.Expansion.Generation
	}
	if award.provenance != *c.Billing || award.run != c.Binding.RunID || award.node != c.Binding.NodeID || award.unit != c.Unit || award.generation != generation {
		return nil, authorityError(hosterr.IntegrityFailure, "Cloud allocation differs from its award")
	}
	_, class, _, err := billingPriceTx(ctx, tx, award)
	if err != nil {
		return nil, err
	}
	memory := CPUClassMemoryBytes(class)
	if class <= 0 || memory <= 0 {
		return nil, authorityError(hosterr.IntegrityFailure, "Cloud allocation has no priced resources")
	}
	return &match.Resources{Cores: float64(class), MemoryBytes: memory}, nil
}

func awardSelectorsTx(ctx context.Context, tx *storeTx, team Team, unit UnitRef) ([]string, error) {
	id := string(unit.RunID)
	if unit.Kind == capability.UnitNode {
		row, err := readNodeTx(ctx, tx, team, runspec.NodeRef{RunID: unit.RunID, NodeID: unit.NodeID})
		return row.Execution.Requires.Value, err
	}
	spec, err := readClaimSpecTx(ctx, tx, team, id)
	if err != nil {
		return nil, err
	}
	if spec != nil {
		if options := spec.Resolved.Settings.Options; options != nil {
			return options.Requires.Value, nil
		}
		return nil, nil
	}
	request, err := sealedRequestTx(ctx, tx, team, id)
	return request.Request.Options.Requires.Value, err
}
