package store_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"

	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type replayMembershipStore struct {
	s      *store.Store
	tenant *store.Tenant
	plan   store.PlanAcceptance
	source runstate.NodeRow
	award  capability.AuthorityRef
	ref    runspec.NodeRef
}

func newReplayMembershipStore(t *testing.T, members ...string) replayMembershipStore {
	t.Helper()
	ctx := t.Context()
	s, err := storetest.New(t).TryOpen(store.WithPolicies(sealStorePolicies))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	tenant, plan, err := acceptStoreGeneratedPlan(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	source, err := finishGeneratedDependencyJob(ctx, s, tenant, plan, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acceptGeneratedChildren(ctx, s, tenant, plan, source, members...); err != nil {
		t.Fatal(err)
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(plan.RunID), NodeID: runspec.NodeID(members[0])}
	if _, err := tenant.TransitionNode(ctx, store.ReadyNode{Ref: ref, Actor: plan.Actor}); err != nil {
		t.Fatal(err)
	}
	claim, err := s.AsOperator().ClaimUnit(ctx, store.UnitDemand{CapabilityPrefix: plan.Actor.CapabilityPrefix, Target: &store.UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}})
	if err != nil {
		t.Fatal(err)
	}
	return replayMembershipStore{s: s, tenant: tenant, plan: plan, source: source, award: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: claim.Award.CapabilityPrefix}, ref: ref}
}

func TestReplayMembershipNamesTheAwardedJobsExpansionUnderItsLiveAward(t *testing.T) {
	for _, change := range []string{"none", "other_member", "reclaimed", "drifted_sibling", "missing_sibling"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			f := newReplayMembershipStore(t, "child", "other")
			read, want := f.ref, apierr.Code("")
			var err error
			switch change {
			case "other_member":
				read.NodeID, want = "other", hosterr.Forbidden
			case "reclaimed":
				_, err = teststore.Exec(ctx, f.s, `UPDATE nodes SET claimed_by='another-holder' WHERE team=? AND run_id=? AND node_id='child'`, acceptanceTeam, f.plan.RunID)
				want = hosterr.Forbidden
			case "drifted_sibling":
				_, err = teststore.Exec(ctx, f.s, `UPDATE nodes SET spec_hash='tampered' WHERE team=? AND run_id=? AND node_id='other'`, acceptanceTeam, f.plan.RunID)
				want = hosterr.PlanDrift
			case "missing_sibling":
				_, err = teststore.Exec(ctx, f.s, `DELETE FROM nodes WHERE team=? AND run_id=? AND node_id='other'`, acceptanceTeam, f.plan.RunID)
				want = hosterr.PlanDrift
			}
			if err != nil {
				t.Fatal(err)
			}
			membership, err := f.tenant.ReadReplayMembership(ctx, f.award, read)
			if want != "" {
				var refused *apierr.Error
				if !errors.As(err, &refused) || refused.Code != want {
					t.Fatalf("membership after %s = %v, want %s", change, err, want)
				}
				return
			}
			snapshot, err := f.tenant.ReadSnapshot(ctx, f.plan.RunID)
			if err != nil {
				t.Fatal(err)
			}
			expected := runstate.ReplayMembership{Expansions: []runstate.ReplayExpansion{{Source: f.source.Ref, SourceGeneration: int64(f.source.Generation), BodyHash: snapshot.Expansions[0].BodyHash, Members: []string{"child", "other"}}}}
			if !reflect.DeepEqual(membership, expected) {
				t.Fatalf("membership = %+v, want %+v", membership, expected)
			}
		})
	}
}

func TestReplayMembershipStatementsDoNotGrowWithTheExpansion(t *testing.T) {
	statements := func(members int) store.StatementCount {
		ids := make([]string, members)
		for i := range ids {
			ids[i] = fmt.Sprintf("member-%03d", i)
		}
		f := newReplayMembershipStore(t, ids...)
		count := f.s.TestOnlyCountQueries(t)
		membership, err := f.tenant.ReadReplayMembership(t.Context(), f.award, f.ref)
		if err != nil || len(membership.Expansions) != 1 || len(membership.Expansions[0].Members) != members {
			t.Fatalf("membership of %d members: %+v %v", members, membership, err)
		}
		return count.Take()
	}
	few, many := statements(3), statements(256)
	t.Logf("statements per replay-membership read: %d at 3 members, %d at 256 members", few.Statements, many.Statements)
	if many.Statements != few.Statements {
		t.Fatalf("replay membership sent %d statements for 256 members and %d for 3", many.Statements, few.Statements)
	}
}
