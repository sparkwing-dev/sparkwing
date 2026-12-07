package store

import (
	"errors"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestLateHoldRenewalKeepsTheStop(t *testing.T) {
	CheckLateHoldRenewal(t, authorityStore(t))
}

func CheckLateHoldRenewal(t *testing.T, s *Store) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	claim, actor := meteredUnitClaim(t, s, demand)
	tenant := &Tenant{s: s, team: "a"}
	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	admitExecution(t, tenant, actor)
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	// safety: rounding billed compute up to a whole second lets the funded lease outlast the hold even at 60 seconds.
	*now = now.Add(1250 * time.Millisecond)
	beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(125 * time.Millisecond)
	drain := now.Add(time.Minute)
	if _, err := tenant.TestOnlyHoldForDispute(ctx, "late-hold", "", "dispute", *now); err != nil {
		t.Fatal(err)
	}
	*now = drain.Add(125 * time.Millisecond)
	if !now.Before(beat.ExpiresAt) {
		t.Fatalf("test needs a live lease after the hold drain: expiry=%v drain=%v", beat.ExpiresAt, drain)
	}
	if _, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true); err == nil {
		t.Fatal("renewal succeeded past the hold drain")
	} else if refusal, ok := errors.AsType[*ErrIllegalTransition](err); !ok || refusal.Reason != ReasonHolderRights {
		t.Fatalf("late renewal refused with %v; want holder rights refusal", err)
	}
	row, err := tenant.ReadNode(ctx, ref)
	if err != nil || row.LeaseExpiresAt == nil || !row.LeaseExpiresAt.Equal(beat.ExpiresAt) {
		t.Fatalf("renewal changed the lease: %+v, %v", row.LeaseExpiresAt, err)
	}
	var reason string
	var persistedDrain *int64
	if err := s.db.QueryRowContext(ctx, `SELECT stop_reason,drain_deadline_at FROM billing_awards WHERE team='a'`).Scan(&reason, &persistedDrain); err != nil {
		t.Fatal(err)
	}
	if reason == "" || persistedDrain == nil || *persistedDrain != drain.UnixNano() || row.CancelRequestedAt == nil {
		t.Fatalf("late hold rolled back its stop: reason=%q, drain=%v, cancel_requested=%v", reason, persistedDrain, row.CancelRequestedAt)
	}
}
