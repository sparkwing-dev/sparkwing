package store

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
)

func signaled(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestRunWatchWakesForAWriteMarkedBeforeTheFirstWatch(t *testing.T) {
	for name, mark := range map[string]func(*storeTx){
		"run":        func(tx *storeTx) { tx.noteRunChange("a", "run") },
		"revocation": func(tx *storeTx) { tx.noteRevocation() },
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			tx, err := s.beginTx(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// hack: the writer pauses between marking and committing while the store's first watch arms.
			mark(tx)
			watch := s.WatchRun("a", "run")
			defer watch.Release()
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if woken := signaled(watch.Run) || signaled(watch.Authority); !woken {
				t.Fatal("a commit marked before the first watch armed did not wake it")
			}
		})
	}
}

func TestShorteningAUnitLeaseWakesOnlyItsRun(t *testing.T) {
	s, demand := unitClaimFixture(t)
	ctx := t.Context()
	claim, err := s.AsOperator().ClaimUnit(ctx, demand)
	if err != nil {
		t.Fatal(err)
	}
	watch, other := s.WatchRun(claim.Team, claim.RunID), s.WatchRun(claim.Team, "other")
	defer watch.Release()
	defer other.Release()
	if err := s.inTx(ctx, func(tx *storeTx) error {
		return shortenUnitLeaseTx(ctx, tx, claim.Team, *demand.Target, int64(claim.Award.Generation), tx.now(ctx).UnixNano())
	}); err != nil {
		t.Fatal(err)
	}
	if !signaled(watch.Run) || signaled(other.Run) {
		t.Fatal("shortening a unit lease must wake the owning run's readers")
	}
}

func TestLogoutWakesHeldReads(t *testing.T) {
	s, account, _ := sessionRuntimeStore(t)
	cipher, err := secrets.NewCipher(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	s.csrfCipher = cipher
	raw, _, _, err := s.AsOperator().CreateAccountSession(t.Context(), account, "a", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	watch := s.WatchRun("a", "run")
	defer watch.Release()
	if _, err := s.AsOperator().DeleteSession(raw); err != nil {
		t.Fatal(err)
	}
	if !signaled(watch.Authority) {
		t.Fatal("logout did not wake held reads")
	}
}

func TestRunWatchReleaseRetiresItsSlots(t *testing.T) {
	s := newTestStore(t)
	first, second := s.WatchRun("a", "run"), s.WatchRun("a", "other")
	first.Release()
	first.Release()
	second.Release()
	r := &s.runSignals
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.runs) != 0 || len(r.teams) != 0 || r.authority != nil || r.watching.Load() != 0 {
		t.Fatalf("released watches kept slots: runs=%d teams=%d authority=%v watching=%d", len(r.runs), len(r.teams), r.authority != nil, r.watching.Load())
	}
}

func TestAuthorityUntilIsTheEarliestEnd(t *testing.T) {
	base := time.Unix(1_000, 0)
	at := func(d time.Duration) *time.Time { v := base.Add(d); return &v }
	for name, test := range map[string]struct {
		chain []capability.Capability
		state capability.BindingState
		want  time.Duration
	}{
		"owner lease":         {[]capability.Capability{{}}, capability.BindingState{LeaseExpiresAt: base.Add(time.Minute)}, time.Minute},
		"credential expiry":   {[]capability.Capability{{ExpiresAt: at(time.Second)}}, capability.BindingState{LeaseExpiresAt: base.Add(time.Minute)}, time.Second},
		"ancestor expiry":     {[]capability.Capability{{}, {ExpiresAt: at(2 * time.Second)}}, capability.BindingState{LeaseExpiresAt: base.Add(time.Minute)}, 2 * time.Second},
		"rotation grace":      {[]capability.Capability{{}, {RevokedAt: at(3 * time.Second)}}, capability.BindingState{LeaseExpiresAt: base.Add(time.Minute)}, 3 * time.Second},
		"binding deadline":    {[]capability.Capability{{Binding: capability.Binding{Deadline: at(4 * time.Second)}}}, capability.BindingState{LeaseExpiresAt: base.Add(time.Minute)}, 4 * time.Second},
		"evaluation lease":    {[]capability.Capability{{}}, capability.BindingState{Expansion: &capability.ExpansionState{ExpiresAt: base.Add(5 * time.Second)}}, 5 * time.Second},
		"later ancestor ends": {[]capability.Capability{{ExpiresAt: at(time.Second)}, {ExpiresAt: at(time.Hour)}}, capability.BindingState{}, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			chain := make([]authorityNode, len(test.chain))
			for i, c := range test.chain {
				chain[i].principal.Capability = c
			}
			if got := authorityUntil(chain, test.state); !got.Equal(base.Add(test.want)) {
				t.Fatalf("authority until %v, want %v", got.Sub(base), test.want)
			}
		})
	}
}

func TestRotationWakesHeldReadsAndRevokesAtItsGrace(t *testing.T) {
	s, spec := machineEnrollment(t)
	issued, err := s.AsOperator().ProvisionCapability(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	watch := s.WatchRun("a", "run")
	defer watch.Release()
	a := inventoryAuthorization(t, s, runstate.Actor{Authority: *spec.Authority}, "a", issued.Capability.Prefix)
	if _, err := (&Tenant{s: s, team: "a"}).RotateCapability(t.Context(), a, time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	if !signaled(watch.Authority) {
		t.Fatal("rotation did not wake held reads")
	}
	tx, err := s.beginSnapshotReadTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	old, err := loadCapabilityTx(t.Context(), tx, issued.Capability.Prefix)
	if err != nil {
		t.Fatal(err)
	}
	chain := []authorityNode{{principal: capability.Principal{Capability: old}}}
	if until := authorityUntil(chain, capability.BindingState{}); old.RevokedAt == nil || !until.Equal(*old.RevokedAt) || !until.After(s.now()) {
		t.Fatalf("rotated credential ends at %v, revoked at %v", until, old.RevokedAt)
	}
}

func TestRelabelledCreatorWakesItsRunsHeldReads(t *testing.T) {
	s, _ := unitClaimFixture(t)
	rewriteSchemaExec(t, s.db, `UPDATE runs SET created_principal='departing' WHERE team='a' AND id='run'`)
	watch, other := s.WatchRun("a", "run"), s.WatchRun("a", "other")
	defer watch.Release()
	defer other.Release()
	if err := s.inTx(t.Context(), func(tx *storeTx) error { return s.AsOperator().relabelPrincipalTx(t.Context(), tx, "departing") }); err != nil {
		t.Fatal(err)
	}
	if !signaled(watch.Run) || signaled(other.Run) {
		t.Fatal("relabelling a run's creator, a placement input, did not wake only that run's held reads")
	}
}

func TestLogWatchWakesOnSegmentCommitWithoutWakingOwner(t *testing.T) {
	s, tenant, actor, attempt := resultFixture(t)
	if s.Dialect() != DialectSQLite {
		t.Skip("log waits use the local SQLite commit signal")
	}
	owner := s.WatchRun(tenant.Team(), attempt.RunID)
	defer owner.Release()
	logs := s.WatchLogs(tenant.Team(), attempt.RunID)
	defer logs.Release()
	other := s.WatchLogs(tenant.Team(), "another-run")
	defer other.Release()
	commit := logCommit(actor, attempt)
	if err := tenant.RecordSegments(t.Context(), commit); err != nil {
		t.Fatal(err)
	}
	if !signaled(logs.Logs) || signaled(owner.Run) || signaled(owner.Team) || signaled(other.Logs) {
		t.Fatal("segment commit did not wake exactly the run's log watch")
	}
	if view, err := tenant.ReadLogSegments(t.Context(), actor, blob.LogReadRequest{Subject: commit.Subject}); err != nil || len(view.Segments) != 1 {
		t.Fatalf("woken reader found %d segments: %v", len(view.Segments), err)
	}
}
