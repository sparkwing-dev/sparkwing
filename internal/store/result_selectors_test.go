package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

type resultSelectors struct{ Output, Manifest *blob.RecordKey }

func TestTerminalRecordSelectorsProperty(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 1.7s measured in the short class; the full suite runs it")
	}
	random := rand.New(rand.NewPCG(8341, 72))
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			tenant, _, _ := reconcileFixture(t)
			output := blob.RecordKey{Team: "a", Kind: blob.KindOutput, Name: fmt.Sprintf("%x:/雪", random.Uint64())}
			manifest := output
			manifest.Kind, manifest.Name = blob.KindManifest, fmt.Sprintf("%x:%s", random.Uint64(), output.Name)
			want := resultSelectors{Output: &output, Manifest: &manifest}
			if i%3 == 0 {
				want.Output = nil
			}
			if i%3 == 1 {
				want.Manifest = nil
			}
			tenant.s.resultRecords = nodeResultRecordsFunc(func(context.Context, *storeTx, Team, runstate.Actor, runstate.NodeRow, runstate.NodeResult) error {
				return nil
			})
			ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
			holder := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "claim"}, CapabilityPrefix: "claim", NodeFence: runspec.NodeFence{RunID: "run", NodeID: "job", Holder: "runner", Generation: 2}}
			change := nodeTransition{Ref: ref, Actor: holder, To: runstate.NodeSuccess, Cause: runstate.CauseReport, SourceAttempt: sourceAttempt(3), Extra: transitionExtra{Result: &runstate.NodeResult{Outcome: runstate.NodeSuccess, OutputRecord: want.Output, ManifestRecord: want.Manifest}}}
			if _, err := tenant.TransitionNode(t.Context(), change); err != nil {
				t.Fatal(err)
			}
			rewriteSchemaExec(t, tenant.s.db, `DELETE FROM events`)
			node, err := tenant.ReadNode(t.Context(), ref)
			if err != nil {
				t.Fatal(err)
			}
			assertResultSelectors(t, node, want)
			snapshot, err := tenant.ReadSnapshot(t.Context(), string(ref.RunID))
			if err != nil || len(snapshot.Nodes) != 1 {
				t.Fatalf("snapshot: %+v, %v", snapshot, err)
			}
			assertResultSelectors(t, snapshot.Nodes[0], want)
			foreign := &Tenant{s: tenant.s, team: "b"}
			if _, err := foreign.ReadNode(t.Context(), ref); err == nil {
				t.Fatal("foreign tenant read terminal selectors")
			}
		})
	}
}

func assertResultSelectors(t *testing.T, node runstate.NodeRow, want resultSelectors) {
	t.Helper()
	got := resultSelectors{Output: node.OutputRecord, Manifest: node.ManifestRecord}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("terminal selectors: got %+v, want %+v", got, want)
	}
}
