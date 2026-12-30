package nodehost

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

// CheckAwaitingGroupHolder runs two owners supplied with the runner loop's contexts. The first
// holds a box group while its job awaits a child; the second needs that group for its only job.
func CheckAwaitingGroupHolder(t *testing.T, host func(context.Context, func(context.Context) error, func(context.Context) error) error) {
	t.Helper()
	plan := capacityPlan("queue", 0, "job")
	plan.Jobs[0].Concurrency[0].Scope = new("box")
	first := newStoreHostFixture(t, plan)
	second := newStoreHostFixtureOn(t, first.Store, plan, runspec.Options{})
	releaseRemote(t, first, "job")
	releaseRemote(t, second, "job")
	_, parent := claimRemote(t, first, "job")
	gate := ComposeStartGate(first.Tenant, nil, false)
	var secondOwns chan struct{}
	awaitChild := func(ctx context.Context) error {
		Prepared(ctx)
		return gate.claimedNode(ctx, parent, nil, func(ctx context.Context) error {
			ctx, activity, stop := executorProgressContext(ctx, 0)
			defer stop()
			childEnded := activity.Await()
			select {
			case <-secondOwns:
			case <-ctx.Done():
			}
			childEnded()
			if err := context.Cause(ctx); err != nil {
				return err
			}
			return first.report(ctx, parent, runstate.NodeSuccess)
		})
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(second.Input.RunID), NodeID: "job"}
	demand := store.UnitDemand{CapabilityPrefix: second.Control.CapabilityPrefix, Target: &store.UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}}
	waitForGroup := func(ctx context.Context) error {
		close(secondOwns)
		for {
			// safety: watch the parent run before claiming so a concurrent job report cannot be missed.
			watch := first.Store.WatchRun(first.Tenant.Team(), first.Input.RunID)
			_, err := second.Store.AsOperator().ClaimUnit(ctx, demand)
			if errors.Is(err, store.ErrNotFound) {
				select {
				case <-watch.Run:
					watch.Release()
					continue
				case <-ctx.Done():
					err = context.Cause(ctx)
				}
			}
			watch.Release()
			if err != nil {
				return err
			}
			break
		}
		row, err := second.Tenant.ReadNode(ctx, ref)
		if err != nil {
			return err
		}
		next, err := NewNodeInput(second.Accepted, row, parent.Engine, second.Input.GrantedRunner)
		if err != nil {
			return err
		}
		return second.report(ctx, next, runstate.NodeSuccess)
	}
	synctest.Test(t, func(t *testing.T) {
		// safety: a channel made outside the bubble would stop fake time, and the timeout below with it.
		secondOwns = make(chan struct{})
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := host(ctx, awaitChild, waitForGroup); err != nil {
			t.Errorf("runner: %v", err)
		}
	})
	for _, f := range []*storeHostFixture{first, second} {
		if row := capacityRow(t, f, "job"); row.Outcome != runstate.NodeSuccess {
			t.Errorf("run %s job: status=%s outcome=%q claimed_by=%q, want success", f.Input.RunID, row.Status, row.Outcome, row.ClaimedBy)
		}
	}
}
