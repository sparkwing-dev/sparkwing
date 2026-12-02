package store

import (
	"database/sql"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestOwnerRowsVersionInputsRequireReplacementRowsOrResync(t *testing.T) {
	initial := ownerRowsCursor{scope: ownerRowsScope{cancelAt: sql.NullInt64{Int64: 1, Valid: true}}, revision: 10}
	_, baseline := initial.version()
	for _, test := range []struct {
		name  string
		edit  func(*ownerRowsCursor)
		delta bool
	}{
		{"store instance", func(c *ownerRowsCursor) { c.scope.storeEpoch = "restarted" }, false},
		{"run history", func(c *ownerRowsCursor) { c.scope.runEpoch = "restored" }, false},
		{"team", func(c *ownerRowsCursor) { c.scope.team = "other" }, false},
		{"run identity", func(c *ownerRowsCursor) { c.scope.runID = "other" }, false},
		{"authority kind", func(c *ownerRowsCursor) { c.scope.authority.Kind = capability.AuthorityCapability }, false},
		{"authority identity", func(c *ownerRowsCursor) { c.scope.authority.ID = "other" }, false},
		{"owner generation", func(c *ownerRowsCursor) { c.scope.generation++ }, false},
		{"topology", func(c *ownerRowsCursor) { c.scope.topology++ }, false},
		{"spec", func(c *ownerRowsCursor) { c.scope.spec = "sealed" }, false},
		{"plan", func(c *ownerRowsCursor) { c.scope.plan = "amended" }, false},
		{"run state sequence", func(c *ownerRowsCursor) { c.scope.stateSeq++ }, false},
		{"run state digest", func(c *ownerRowsCursor) { c.scope.stateDigest = "settled" }, false},
		{"run state", func(c *ownerRowsCursor) { c.scope.state = "running" }, false},
		{"cancellation timestamp", func(c *ownerRowsCursor) { c.scope.cancelAt.Int64++ }, false},
		{"cancellation set", func(c *ownerRowsCursor) { c.scope.cancelAt.Valid = false }, false},
		{"cancellation reason", func(c *ownerRowsCursor) { c.scope.cancelReason = "requested" }, false},
		{"placement", func(c *ownerRowsCursor) { c.allowed = []runspec.NodeID{"build"} }, false},
		{"stamped rows", func(c *ownerRowsCursor) { c.revision++ }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			next := initial
			test.edit(&next)
			scope, version := next.version()
			if version == baseline {
				t.Fatal("input change did not change the version")
			}
			_, delta := ownerRowsBase(baseline, scope, next.revision)
			if delta != test.delta {
				t.Fatalf("eligible for delta: %t, want %t", delta, test.delta)
			}
			if next.scope != initial.scope {
				if _, delta := ownerRowsBase(baseline, scope, next.revision+1); delta {
					t.Fatal("a concurrent row change did not resync the changed scope")
				}
			}
		})
	}
}
