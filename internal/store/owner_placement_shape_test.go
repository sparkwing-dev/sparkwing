package store

import (
	"fmt"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

func TestOwnerPlacementShapeKeepsOnlyReadSettings(t *testing.T) {
	OwnerPlacementShapeKey(t, func(t *testing.T) *Store { return openFileTestStore(t) })
}

// hack: each edit changes one field of a planned job's sealed settings, on top of the origin
// keys that already name the job.
func setting(field string, value any) func(map[string]any) {
	return func(settings map[string]any) { settings[field].(map[string]any)["value"] = value }
}

func origin(field, key string) func(map[string]any) {
	return func(settings map[string]any) {
		settings[field].(map[string]any)["origin"] = map[string]any{"layer": "pipeline_code", "file": "", "key": key}
	}
}

// OwnerPlacementShapeKey checks, in the supplied dialect, that jobs whose sealed settings differ
// only in fields the placement rule does not read share one shape, that jobs differing in a
// field it reads do not, and that every job's grouped answer is the answer it gets alone.
func OwnerPlacementShapeKey(t *testing.T, open func(*testing.T) *Store) {
	unread := map[string]func(map[string]any){
		"concurrency": func(s map[string]any) {
			s["concurrency"] = []any{map[string]any{"group": "deploy", "scope": "run", "capacity": 1, "cost": 1, "on_limit": "queue", "queue_timeout_ms": 1000}}
		},
		"timeout":             setting("timeout", 5*time.Minute),
		"no progress timeout": setting("no_progress_timeout", time.Minute),
		"approval wait":       setting("approval_wait", time.Hour),
		"retry":               setting("retry", 3),
		"retry backoff":       setting("retry_backoff", time.Second),
		"memo ttl":            setting("memo_ttl", time.Hour),
		"cores":               func(s map[string]any) { s["cores"] = 0.25 },
		"cores omitted":       func(s map[string]any) { delete(s, "cores") },
		"requires origin":     origin("requires", "repository.requires"),
		"requires unset":      func(s map[string]any) { s["requires"].(map[string]any)["set"] = false },
		"prefers origin":      origin("prefers", "repository.prefers"),
		"timeout origin":      origin("timeout", "defaults.timeout"),
		"unknown field":       func(s map[string]any) { s["future"] = "value" },
	}
	// hack: indexing a job turns its required labels into claim requirements, which the shape
	// names apart, so each requires edit appears both indexed and not; preferences index nothing.
	requires := []func(map[string]any){setting("requires", []string{"gpu"}), setting("requires", []string{"name=runner"})}
	prefers := []func(map[string]any){setting("prefers", []string{"name=preferred"}), setting("prefers", []string{"class=agent"})}
	jobs := 1 + 2*len(unread) + 2*len(requires) + len(prefers)
	tenant, authority := ownerSnapshotScaleFixture(t, open(t), jobs)
	s := tenant.s
	s.claimProfiles = claimProfileFake{profile: match.Profile{}}
	now := s.now()
	next := 1
	edit := func(change func(map[string]any), reindex bool) {
		id := fmt.Sprintf("leaf-%05d", next)
		next++
		s.testOnlyExec(t, `UPDATE nodes SET execution_json=? WHERE team='a' AND run_id='run' AND node_id=?`, plannedJobExecution(t, id, change), id)
		if reindex {
			indexFixtureUnit(t, s, "a", UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: runspec.NodeID(id)})
		}
	}
	for _, change := range unread {
		edit(change, false)
		edit(change, true)
	}
	for _, change := range requires {
		edit(change, false)
		edit(change, true)
	}
	for _, change := range prefers {
		edit(change, false)
	}
	// hack: every job is placed 2 s ago, inside the preferred runner's 10 s hold.
	ready := now.Add(-2 * time.Second).UnixNano()
	s.testOnlyExec(t, `UPDATE nodes SET ready_at=?,queue_started_at=? WHERE team='a' AND run_id='run'`, ready, ready)

	tx, err := s.beginSnapshotReadTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := claimSQL{dialect: s.dialect, projected: true}
	var shapes int
	err = tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM (SELECT DISTINCT `+q.projectedShape()+` FROM nodes n CROSS JOIN (SELECT CAST(? AS BIGINT) AS now) clock WHERE n.team='a' AND n.run_id='run') shapes`, now.UnixNano()).Scan(&shapes)
	rollbackOrLog(tx)
	if err != nil {
		t.Fatal(err)
	}
	// safety: every unread edit joins the unedited job's shape, and each read edit makes its own.
	if want := 1 + 2*len(requires) + len(prefers); shapes != want {
		t.Fatalf("%d shapes, want %d: one for the jobs differing only in unread settings and one per read edit", shapes, want)
	}

	ctx := WithClaimPlacement(t.Context(), ClaimPlacement{Preferences: []PlacementPreference{{Prefers: []string{"name=preferred"}, Hold: 10 * time.Second}, {}}, Liveness: time.Minute})
	preferred := authorityRoot("preferred", "a")
	authorityPersist(t, s, preferred)
	if err := s.AsOperator().RecordRunnerPoll(ctx, UnitDemand{CapabilityPrefix: preferred.Prefix}); err != nil {
		t.Fatal(err)
	}
	owner, err := s.AsOperator().ResolveAuthority(ctx, authority)
	if err != nil {
		t.Fatal(err)
	}
	// safety: inside the hold a job's own preferences replace the held policy, so they change
	// its answer; past it only its indexed requirements do.
	for _, at := range []time.Time{now, now.Add(20 * time.Second)} {
		s.clock = func() time.Time { return at }
		snapshot, err := tenant.ReadOwnerSnapshot(ctx, authority, "run")
		if err != nil {
			t.Fatal(err)
		}
		tx, err := s.beginSnapshotReadTx(ctx)
		if err != nil {
			t.Fatal(err)
		}
		allowed := 0
		for _, node := range snapshot.Nodes {
			alone, err := ownerExecutionEligibleTx(ctx, tx, owner, node.Ref)
			if err != nil {
				rollbackOrLog(tx)
				t.Fatal(err)
			}
			if alone != node.OwnerExecution.Allowed {
				rollbackOrLog(tx)
				t.Fatalf("at +%s, %s: grouped answer %v, alone %v", at.Sub(now), node.Ref.NodeID, node.OwnerExecution.Allowed, alone)
			}
			if alone {
				allowed++
			}
		}
		rollbackOrLog(tx)
		if allowed == 0 || allowed == len(snapshot.Nodes) {
			t.Fatalf("at +%s, %d of %d jobs allowed; the read settings must change some answers", at.Sub(now), allowed, len(snapshot.Nodes))
		}
	}
}
