package store_test

import (
	"errors"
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

func TestReplayMembershipNamesTheAwardedJobsExpansionUnderItsLiveAward(t *testing.T) {
	for _, change := range []string{"none", "other_member", "reclaimed", "drifted_sibling"} {
		t.Run(change, func(t *testing.T) {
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
			if _, err := acceptGeneratedChildren(ctx, s, tenant, plan, source); err != nil {
				t.Fatal(err)
			}
			ref := runspec.NodeRef{RunID: runspec.RunID(plan.RunID), NodeID: "child"}
			if _, err := tenant.TransitionNode(ctx, store.ReadyNode{Ref: ref, Actor: plan.Actor}); err != nil {
				t.Fatal(err)
			}
			claim, err := s.AsOperator().ClaimUnit(ctx, store.UnitDemand{CapabilityPrefix: plan.Actor.CapabilityPrefix, Target: &store.UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}})
			if err != nil {
				t.Fatal(err)
			}
			award := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: claim.Award.CapabilityPrefix}
			read, want := ref, apierr.Code("")
			switch change {
			case "other_member":
				read.NodeID, want = "other", hosterr.Forbidden
			case "reclaimed":
				_, err = teststore.Exec(ctx, s, `UPDATE nodes SET claimed_by='another-holder' WHERE team=? AND run_id=? AND node_id='child'`, acceptanceTeam, plan.RunID)
				want = hosterr.Forbidden
			case "drifted_sibling":
				_, err = teststore.Exec(ctx, s, `UPDATE nodes SET spec_hash='tampered' WHERE team=? AND run_id=? AND node_id='other'`, acceptanceTeam, plan.RunID)
				want = hosterr.PlanDrift
			}
			if err != nil {
				t.Fatal(err)
			}
			membership, err := tenant.ReadReplayMembership(ctx, award, read)
			if want != "" {
				var refused *apierr.Error
				if !errors.As(err, &refused) || refused.Code != want {
					t.Fatalf("membership after %s = %v, want %s", change, err, want)
				}
				return
			}
			snapshot, err := tenant.ReadSnapshot(ctx, plan.RunID)
			if err != nil {
				t.Fatal(err)
			}
			expected := runstate.ReplayMembership{Expansions: []runstate.ReplayExpansion{{Source: source.Ref, SourceGeneration: int64(source.Generation), BodyHash: snapshot.Expansions[0].BodyHash, Members: []string{"child", "other"}}}}
			if !reflect.DeepEqual(membership, expected) {
				t.Fatalf("membership = %+v, want %+v", membership, expected)
			}
		})
	}
}
