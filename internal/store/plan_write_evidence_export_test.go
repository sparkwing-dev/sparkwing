package store

import (
	"context"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// WritePlanWithoutSettlementForTest isolates the acceptance writer from the
// scheduler that may validate the graph a second time.
func (t *Tenant) WritePlanWithoutSettlementForTest(ctx context.Context, request PlanAcceptance) error {
	return t.s.inTx(ctx, func(tx *storeTx) error {
		run, err := readRunTx(ctx, tx, t.team, request.RunID)
		if err != nil {
			return err
		}
		spec, body, err := preparePlanSealTx(ctx, tx, t.team, request, run)
		if err != nil {
			return err
		}
		return writeAcceptedPlanTx(ctx, tx, t.team, request.RunID, spec, body, int64(request.Actor.Owner.Generation))
	})
}

// WriteExpansionWithRowsForTest changes the intended rows after the accepted
// body has been derived and before the writer validates their correspondence.
func (t *Tenant) WriteExpansionWithRowsForTest(ctx context.Context, request ExpansionSubmission, change func([]nodewire.JobSpec) []nodewire.JobSpec) error {
	return t.s.inTx(ctx, func(tx *storeTx) error {
		snapshot, err := readSnapshotTx(ctx, tx, t.team, string(request.Source.RunID))
		if err != nil {
			return err
		}
		accepted, err := prepareExpansionTx(ctx, tx, t.team, request, snapshot)
		if err != nil {
			return err
		}
		accepted.plan.Jobs = change(accepted.plan.Jobs)
		_, err = insertExpansionTx(ctx, tx, t.team, request, snapshot, accepted)
		return err
	})
}
