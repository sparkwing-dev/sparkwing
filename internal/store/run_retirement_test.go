package store_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// safety: retirementShape sizes a fixture run so its retirement needs several log, job and event batches.
type retirementShape struct{ nodes, events, slots int }

var largeRetiringRun = retirementShape{nodes: 250, events: 4500, slots: 700}

func retirementExec(t *testing.T, st *store.Store, query string, args ...any) {
	t.Helper()
	if _, err := st.DB().Exec(storetest.Rebind(st, query), args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func retirementTeam(t *testing.T, st *store.Store, team string) {
	t.Helper()
	retirementExec(t, st, `INSERT INTO teams(name,created_at,updated_at) VALUES (?,1,1)`, team)
}

// safety: retirementRun stores a finished run with jobs, events, log slots and the run-linked rows retirement removes.
func retirementRun(t *testing.T, st *store.Store, team, id string, number int, finished time.Time, shape retirementShape) {
	t.Helper()
	retirementExec(t, st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,
repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
VALUES (?,?,?,'pipeline','failed',?,'request',1,'gh:1','host','execute','account',1,?,'r30',30)`,
		team, id, number, []byte(`{"version":1,"provenance":{"trust":"asserted","pipeline":"pipeline","writer":"account/fixture"}}`), finished.UnixNano())
	retirementExec(t, st, `INSERT INTO run_event_counters(team,run_id,event_count,event_bytes) VALUES (?,?,?,?)`, team, id, shape.events, shape.events)
	requirements := "req-" + id
	retirementExec(t, st, `INSERT INTO claim_requirements(team,id) VALUES (?,?)`, team, requirements)
	retirementExec(t, st, `INSERT INTO claim_requirement_terms(team,requirements,term,label) VALUES (?,?,0,'gpu')`, team, requirements)
	for i := range shape.nodes {
		retirementExec(t, st, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,claim_requirements) VALUES (?,?,?,'pending',?,?,?)`,
			team, id, fmt.Sprintf("job-%04d", i), []byte(`{}`), []byte(`{}`), requirements)
	}
	for i := range shape.events {
		retirementExec(t, st, `INSERT INTO events(team,run_id,seq,kind,ts) VALUES (?,?,?,'log',1)`, team, id, i+1)
	}
	if shape.slots > 0 {
		retirementExec(t, st, `INSERT INTO log_streams(team,run_id,id,subject_kind,generation,unit_kind,prefix,retention_class,created_at,updated_at) VALUES (?,?,'stream','owner_unit',1,'plan','stream','r30',1,1)`, team, id)
	}
	for i := range shape.slots {
		retirementExec(t, st, `INSERT INTO log_slots(team,run_id,stream_id,generation,n,size,committed,object_key,created_at) VALUES (?,?,'stream',1,?,8,1,?,1)`,
			team, id, i, fmt.Sprintf("%s/%s/%d", team, id, i))
	}
	retirementExec(t, st, `INSERT INTO blobs(team,digest,size,created_at) VALUES (?,?,10,1)`, team, "digest-"+id)
	retirementExec(t, st, `INSERT INTO blob_records(team,kind,scope,name,digest,run_id,repo_key,ref_scope,uploader_principal,provenance,source_identity_json,source_kind,source_run_id,verified_ref,verified_default_branch,ref_facts_json,created_at)
VALUES (?,'output',?,'out',?,?,'gh:1','main','principal','cloud',?,'publication',?,0,0,?,1)`, team, id, "digest-"+id, id, []byte(`{}`), id, []byte(`{}`))
	retirementExec(t, st, `INSERT INTO cron_fires(id,schedule_id,due_at,decided_at,outcome,run_id,team) VALUES (?,'nightly',1,1,'fired',?,?)`, "fire-"+id, id, team)
}

// safety: retirementRows counts every row a run owns, keyed by table.
func retirementRows(t *testing.T, st *store.Store, team, id string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	for table, column := range map[string]string{"runs": "id", "nodes": "run_id", "events": "run_id", "log_streams": "run_id", "log_slots": "run_id", "blob_records": "run_id", "cron_fires": "run_id", "run_retirements": "run_id"} {
		var n int
		if err := st.DB().QueryRow(storetest.Rebind(st, `SELECT COUNT(*) FROM `+table+` WHERE team=? AND `+column+`=?`), team, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		rows[table] = n
	}
	var n int
	if err := st.DB().QueryRow(storetest.Rebind(st, `SELECT COUNT(*) FROM claim_requirements WHERE team=? AND id=?`), team, "req-"+id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	rows["claim_requirements"] = n
	return rows
}

func setRunRetentionDays(t *testing.T, st *store.Store, days int64) {
	t.Helper()
	if err := st.AsOperator().SetStorageSettings(t.Context(), store.StorageSettings{RunRetentionDays: days}); err != nil {
		t.Fatal(err)
	}
}

type keyRecorder struct {
	mu      sync.Mutex
	deleted []string
	fail    func(key string) error
}

func (r *keyRecorder) DeleteLogObject(_ context.Context, _, _, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		if err := r.fail(key); err != nil {
			return err
		}
	}
	r.deleted = append(r.deleted, key)
	return nil
}

// safety: driveRetirement marks expired runs and steps every marked run until none is left or a step stalls, counting
// steps; stop ends the drive after that many steps, as a crash would.
func driveRetirement(t *testing.T, st *store.Store, logs blob.LogObjectDeleter, stop int) (steps int, retired []string, failed error) {
	t.Helper()
	op := st.AsOperator()
	for {
		marked, err := op.MarkExpiredRuns(t.Context(), 100)
		if err != nil {
			t.Fatal(err)
		}
		pending, err := op.PendingRetirements(t.Context(), 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(marked) == 0 && len(pending) == 0 {
			return steps, retired, failed
		}
		advanced := false
		for _, run := range pending {
			for {
				if stop >= 0 && steps == stop {
					return steps, retired, failed
				}
				steps++
				progress, err := op.RetireRun(t.Context(), run, logs)
				if err != nil {
					failed = errors.Join(failed, err)
					break
				}
				if progress.Done {
					retired = append(retired, run.RunID)
					advanced = true
					break
				}
				if progress.Waiting || progress.Busy {
					break
				}
				advanced = true
			}
		}
		if !advanced {
			return steps, retired, failed
		}
	}
}

func retirementKeys(team, id string, n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("%s/%s/%d", team, id, i)
	}
	return keys
}

func TestRetirementDeletesTheRunWithEveryRowAndLogObjectItOwns(t *testing.T) {
	st := storetest.Open(t)
	retirementTeam(t, st, "ra")
	retirementTeam(t, st, "rb")
	old := time.Now().Add(-60 * 24 * time.Hour)
	retirementRun(t, st, "ra", "big", 1, old, largeRetiringRun)
	retirementRun(t, st, "ra", "recent", 2, time.Now(), retirementShape{nodes: 3, events: 3, slots: 3})
	retirementRun(t, st, "rb", "foreign", 1, time.Now(), retirementShape{nodes: 3, events: 3, slots: 3})
	keepRecent, keepForeign := retirementRows(t, st, "ra", "recent"), retirementRows(t, st, "rb", "foreign")
	setRunRetentionDays(t, st, 30)
	logs := &keyRecorder{}
	steps, retired, err := driveRetirement(t, st, logs, -1)
	if err != nil || !slices.Equal(retired, []string{"big"}) {
		t.Fatalf("retired %v in %d steps: %v", retired, steps, err)
	}
	if steps < 4 {
		t.Fatalf("a run of %d jobs, %d events and %d log objects retired in %d steps, want bounded batches", largeRetiringRun.nodes, largeRetiringRun.events, largeRetiringRun.slots, steps)
	}
	for table, n := range retirementRows(t, st, "ra", "big") {
		if n != 0 {
			t.Errorf("retired run keeps %d rows in %s", n, table)
		}
	}
	slices.Sort(logs.deleted)
	want := retirementKeys("ra", "big", largeRetiringRun.slots)
	slices.Sort(want)
	if !slices.Equal(logs.deleted, want) {
		t.Fatalf("deleted %d log objects, want the run's %d", len(logs.deleted), len(want))
	}
	if got := retirementRows(t, st, "ra", "recent"); fmt.Sprint(got) != fmt.Sprint(keepRecent) {
		t.Fatalf("recent run rows %v, want %v", got, keepRecent)
	}
	if got := retirementRows(t, st, "rb", "foreign"); fmt.Sprint(got) != fmt.Sprint(keepForeign) {
		t.Fatalf("other team's run rows %v, want %v", got, keepForeign)
	}
}

// safety: seedRetirableBigRun stores a large expired run and a newer run on its branch, so the newer one holds the
// branch's keep floor and the large one is free to retire.
func seedRetirableBigRun(t *testing.T, st *store.Store) {
	t.Helper()
	retirementTeam(t, st, "ra")
	retirementRun(t, st, "ra", "big", 1, time.Now().Add(-60*24*time.Hour), largeRetiringRun)
	retirementRun(t, st, "ra", "recent", 2, time.Now(), retirementShape{nodes: 1, events: 1, slots: 1})
	setRunRetentionDays(t, st, 30)
}

func assertBigRunGone(t *testing.T, st *store.Store, deleted []string) {
	t.Helper()
	for table, n := range retirementRows(t, st, "ra", "big") {
		if n != 0 {
			t.Errorf("resumed retirement keeps %d rows in %s", n, table)
		}
	}
	for _, key := range retirementKeys("ra", "big", largeRetiringRun.slots) {
		if !slices.Contains(deleted, key) {
			t.Fatalf("log object %s was never deleted", key)
		}
	}
	if got := retirementRows(t, st, "ra", "recent")["runs"]; got != 1 {
		t.Fatal("resumed retirement deleted a run inside the retention age")
	}
}

func TestRetirementFinishesAfterAStopAtEveryStep(t *testing.T) {
	baseline := func() int {
		st := storetest.Open(t)
		seedRetirableBigRun(t, st)
		steps, retired, err := driveRetirement(t, st, &keyRecorder{}, -1)
		if err != nil || !slices.Equal(retired, []string{"big"}) {
			t.Fatalf("baseline retired %v: %v", retired, err)
		}
		return steps
	}()
	if baseline < 5 {
		t.Fatalf("a run of %d log objects, %d jobs and %d events retired in %d steps; the stops below would test nothing", largeRetiringRun.slots, largeRetiringRun.nodes, largeRetiringRun.events, baseline)
	}
	for stop := 0; stop < baseline; stop++ {
		t.Run(fmt.Sprintf("stop after %d steps", stop), func(t *testing.T) {
			target := storetest.New(t)
			st := target.Open(t)
			seedRetirableBigRun(t, st)
			first := &keyRecorder{}
			if _, _, err := driveRetirement(t, st, first, stop); err != nil {
				t.Fatal(err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			restarted := target.Open(t)
			second := &keyRecorder{}
			if _, retired, err := driveRetirement(t, restarted, second, -1); err != nil || !slices.Equal(retired, []string{"big"}) {
				t.Fatalf("resumed retirement retired %v: %v", retired, err)
			}
			assertBigRunGone(t, restarted, append(first.deleted, second.deleted...))
		})
	}
}

func TestRetirementSurvivesACrashBetweenAnObjectDeleteAndItsRecord(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	seedRetirableBigRun(t, st)
	op := st.AsOperator()
	marked, err := op.MarkExpiredRuns(t.Context(), 100)
	if err != nil || len(marked) != 1 {
		t.Fatalf("marked %+v: %v", marked, err)
	}
	// safety: the process dies right after the store deleted the first object, before the slot's row is removed.
	ctx, crash := context.WithCancel(t.Context())
	first := &keyRecorder{fail: func(string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		crash()
		return nil
	}}
	if _, err := op.RetireRun(ctx, marked[0], first); err == nil {
		t.Fatal("a step whose process died before recording its deletes reported success")
	}
	if len(first.deleted) == 0 {
		t.Fatal("the crash came before any object was deleted")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := target.Open(t)
	if rows := retirementRows(t, restarted, "ra", "big"); rows["log_slots"] != largeRetiringRun.slots || rows["run_retirements"] != 1 {
		t.Fatalf("after the crash the run keeps %v, want every slot still counted and its mark", rows)
	}
	second := &keyRecorder{}
	if _, retired, err := driveRetirement(t, restarted, second, -1); err != nil || !slices.Equal(retired, []string{"big"}) {
		t.Fatalf("resumed retirement retired %v: %v", retired, err)
	}
	assertBigRunGone(t, restarted, append(first.deleted, second.deleted...))
}

func TestDeletingTheFloorRunBeforeOrAfterTheMarkNeverLeavesAHollowRun(t *testing.T) {
	for _, order := range []string{"floor deleted before marking", "floor deleted after marking"} {
		t.Run(order, func(t *testing.T) {
			st := storetest.Open(t)
			retirementTeam(t, st, "ra")
			shape := retirementShape{nodes: 3, events: 4, slots: 2}
			retirementRun(t, st, "ra", "older", 1, time.Now().Add(-60*24*time.Hour), shape)
			retirementRun(t, st, "ra", "floor", 2, time.Now().Add(-50*24*time.Hour), shape)
			setRunRetentionDays(t, st, 30)
			op := st.AsOperator()
			if order == "floor deleted after marking" {
				if marked, err := op.MarkExpiredRuns(t.Context(), 100); err != nil || len(marked) != 1 || marked[0].RunID != "older" {
					t.Fatalf("marked %+v: %v", marked, err)
				}
			}
			retirementExec(t, st, `DELETE FROM runs WHERE team='ra' AND id='floor'`)
			logs := &keyRecorder{}
			if _, _, err := driveRetirement(t, st, logs, -1); err != nil {
				t.Fatal(err)
			}
			rows := retirementRows(t, st, "ra", "older")
			if order == "floor deleted before marking" {
				if rows["runs"] != 1 || rows["nodes"] != shape.nodes || rows["events"] != shape.events || rows["log_slots"] != shape.slots || len(logs.deleted) != 0 {
					t.Fatalf("the new floor run keeps %v and lost log objects %q, want it whole", rows, logs.deleted)
				}
				return
			}
			for table, n := range rows {
				if n != 0 {
					t.Errorf("a run marked before its floor went keeps %d rows in %s, want it gone with its history", n, table)
				}
			}
			if len(logs.deleted) != shape.slots {
				t.Fatalf("deleted log objects %q, want the marked run's %d", logs.deleted, shape.slots)
			}
		})
	}
}

func TestRetirementKeepsASlotCountedWhenItsObjectDeleteFails(t *testing.T) {
	st := storetest.Open(t)
	retirementTeam(t, st, "ra")
	retirementRun(t, st, "ra", "old", 1, time.Now().Add(-60*24*time.Hour), retirementShape{nodes: 2, events: 2, slots: 3})
	retirementRun(t, st, "ra", "recent", 2, time.Now(), retirementShape{})
	setRunRetentionDays(t, st, 30)
	failing := &keyRecorder{fail: func(key string) error {
		if key == "ra/old/1" {
			return errors.New("bucket unavailable")
		}
		return nil
	}}
	if _, retired, err := driveRetirement(t, st, failing, -1); err == nil || len(retired) != 0 {
		t.Fatalf("retirement over a failed object delete retired %v: %v", retired, err)
	}
	if rows := retirementRows(t, st, "ra", "old"); rows["runs"] != 1 || rows["log_slots"] != 1 || rows["run_retirements"] != 1 {
		t.Fatalf("after a failed object delete the run keeps %v, want the run, its mark and the one undeleted slot", rows)
	}
	// safety: the failed run waits out a backoff; this stands for the backoff having passed.
	retirementExec(t, st, `UPDATE run_retirements SET next_at=0`)
	if _, retired, err := driveRetirement(t, st, &keyRecorder{}, -1); err != nil || !slices.Equal(retired, []string{"old"}) {
		t.Fatalf("retry retired %v: %v", retired, err)
	}
}

func TestRetirementWaitsUntilNoUploadURLCanStoreALogObject(t *testing.T) {
	st := storetest.Open(t)
	retirementTeam(t, st, "ra")
	now := time.Now()
	retirementRun(t, st, "ra", "old", 1, now.Add(-60*24*time.Hour), retirementShape{nodes: 1, events: 1, slots: 2})
	retirementRun(t, st, "ra", "recent", 2, now, retirementShape{})
	retirementExec(t, st, `UPDATE log_slots SET created_at=? WHERE team='ra' AND run_id='old' AND n=1`, now.Add(-time.Minute).UnixNano())
	setRunRetentionDays(t, st, 30)
	st.SetTestClock(t, func() time.Time { return now })
	logs := &keyRecorder{}
	if _, retired, err := driveRetirement(t, st, logs, -1); err != nil || len(retired) != 0 {
		t.Fatalf("retired %v while a log upload URL was live: %v", retired, err)
	}
	if !slices.Equal(logs.deleted, []string{"ra/old/0"}) {
		t.Fatalf("deleted %q, want only the slot whose URL had expired", logs.deleted)
	}
	st.SetTestClock(t, func() time.Time { return now.Add(15 * time.Minute) })
	if _, retired, err := driveRetirement(t, st, logs, -1); err != nil || !slices.Equal(retired, []string{"old"}) {
		t.Fatalf("after the URL deadline retired %v: %v", retired, err)
	}
}

func TestRetirementSharesEachPassAcrossTeams(t *testing.T) {
	st := storetest.Open(t)
	retirementTeam(t, st, "busy")
	retirementTeam(t, st, "quiet")
	old := time.Now().Add(-60 * 24 * time.Hour)
	for i := range 150 {
		retirementExec(t, st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
VALUES ('busy',?,?,'pipeline','failed',?,'request',1,'gh:1','host','execute','account',1,?,'r30',30)`, fmt.Sprintf("busy-%03d", i), i+1, []byte(`{}`), old.Add(time.Duration(i)).UnixNano())
	}
	for i := range 2 {
		retirementExec(t, st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
VALUES ('quiet',?,?,'pipeline','failed',?,'request',1,'gh:1','host','execute','account',1,?,'r30',30)`, fmt.Sprintf("quiet-%d", i), i+1, []byte(`{}`), old.Add(time.Hour).UnixNano())
	}
	for _, team := range []string{"busy", "quiet"} {
		retirementExec(t, st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
VALUES (?,?,1000,'pipeline','failed',?,'request',1,'gh:1','host','execute','account',1,?,'r30',30)`, team, team+"-latest", []byte(`{}`), time.Now().UnixNano())
	}
	setRunRetentionDays(t, st, 30)
	marked, err := st.AsOperator().MarkExpiredRuns(t.Context(), 100)
	if err != nil || len(marked) != 100 {
		t.Fatalf("marked %d: %v", len(marked), err)
	}
	quiet := 0
	for _, run := range marked {
		if run.Team == "quiet" {
			quiet++
		}
	}
	if quiet != 2 {
		t.Fatalf("a full pass marked %d of the quiet team's 2 expired runs", quiet)
	}
	marked, err = st.AsOperator().MarkExpiredRuns(t.Context(), 100)
	if err != nil || len(marked) != 52 {
		t.Fatalf("second pass marked %d: %v", len(marked), err)
	}
}

func TestRetryOfARunMarkedForRetirementIsRefused(t *testing.T) {
	st := storetest.Open(t, store.WithPolicies(sealStorePolicies))
	ctx := t.Context()
	tenant, finish := runCompletionFixture(t, st)
	if _, err := tenant.FinishRunAndUnit(ctx, finish); err != nil {
		t.Fatal(err)
	}
	source, err := tenant.ReadRun(ctx, string(finish.Unit.RunID))
	if err != nil {
		t.Fatal(err)
	}
	retirementExec(t, st, `INSERT INTO run_retirements(team,run_id,reason,marked_at,next_at) VALUES (?,?,'max_age_days',1,1)`, string(tenant.Team()), source.ID)
	_, err = tenant.AdmitRun(ctx, store.IntakeRequest{RetryMode: "all", Authority: source.Request.AuthorityRef, Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.ID}}})
	var refusal *apierr.Error
	if !errors.As(err, &refusal) || refusal.Code != apierr.Conflict || !strings.Contains(refusal.Message, "start a new run") {
		t.Fatalf("retry of a retiring run = %v, want a conflict naming the remedy", err)
	}
	retirementExec(t, st, `DELETE FROM run_retirements`)
	if _, err := tenant.AdmitRun(ctx, store.IntakeRequest{RetryMode: "all", Authority: source.Request.AuthorityRef, Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.ID}}}); err != nil {
		t.Fatalf("retry of an unmarked run: %v", err)
	}
}

func pendingIDs(t *testing.T, st *store.Store) []string {
	t.Helper()
	pending, err := st.AsOperator().PendingRetirements(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, run := range pending {
		ids = append(ids, run.RunID)
	}
	return ids
}

func TestAFailingRetirementBacksOffAndLargeRunsTakeTurns(t *testing.T) {
	st := storetest.Open(t)
	retirementTeam(t, st, "ra")
	now := time.Now()
	retirementRun(t, st, "ra", "broken", 1, now.Add(-62*24*time.Hour), retirementShape{nodes: 1, events: 1, slots: 2})
	retirementRun(t, st, "ra", "big-a", 2, now.Add(-61*24*time.Hour), largeRetiringRun)
	retirementRun(t, st, "ra", "big-b", 3, now.Add(-60*24*time.Hour), largeRetiringRun)
	retirementRun(t, st, "ra", "recent", 4, now, retirementShape{})
	setRunRetentionDays(t, st, 30)
	var ticks atomic.Int64
	st.SetTestClock(t, func() time.Time { return now.Add(time.Duration(ticks.Add(1)) * time.Millisecond) })
	op := st.AsOperator()
	if marked, err := op.MarkExpiredRuns(t.Context(), 100); err != nil || len(marked) != 3 {
		t.Fatalf("marked %+v: %v", marked, err)
	}
	logs := &keyRecorder{fail: func(key string) error {
		if strings.HasPrefix(key, "ra/broken/") {
			return errors.New("bucket unavailable")
		}
		return nil
	}}
	pending, err := op.PendingRetirements(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range pending {
		if _, err := op.RetireRun(t.Context(), run, logs); (err != nil) != (run.RunID == "broken") {
			t.Fatalf("first step of %s: %v", run.RunID, err)
		}
	}
	// safety: the failing run waits out its backoff while the large runs alternate one step at a time.
	for round := range 4 {
		ids := pendingIDs(t, st)
		if slices.Contains(ids, "broken") || len(ids) != 2 {
			t.Fatalf("round %d due runs %v, want both large runs and not the failing one", round, ids)
		}
		run, err := op.PendingRetirements(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := op.RetireRun(t.Context(), run[0], logs); err != nil {
			t.Fatal(err)
		}
		if next := pendingIDs(t, st); next[len(next)-1] != run[0].RunID {
			t.Fatalf("round %d: %s stepped but due order is %v, want it last", round, run[0].RunID, next)
		}
	}
}

func TestMarkingResumesPastRunsItKeptLastPass(t *testing.T) {
	st := storetest.Open(t)
	retirementTeam(t, st, "ra")
	old := time.Now().Add(-90 * 24 * time.Hour).UnixNano()
	// safety: each held run has claimed work, which only the keep check under the run's lock sees, so the candidate
	// query returns it and marking must reject it one by one.
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM r WHERE i < 600)
INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
SELECT 'ra','held-' || i,i,'nightly','failed',?,'request',1,'gh:1','main','host','execute','account',1,CAST(? AS BIGINT) + i,'r30',30 FROM r`, []any{[]byte(`{}`), old}},
		{`INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,claimed_by,capability_prefix,lease_expires_at,generation,started_at,attempt)
SELECT team,id,'job','running',?,?,'runner','cap',1,1,1,1 FROM runs WHERE team = 'ra'`, []any{[]byte(`{}`), []byte(`{}`)}},
	} {
		retirementExec(t, st, statement.query, statement.args...)
	}
	retirementRun(t, st, "ra", "free", 1000, time.Unix(0, old).Add(time.Hour), retirementShape{})
	retirementRun(t, st, "ra", "latest", 1001, time.Now(), retirementShape{})
	setRunRetentionDays(t, st, 30)
	op := st.AsOperator()
	for pass := 1; ; pass++ {
		marked, err := op.MarkExpiredRuns(t.Context(), 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(marked) == 1 && marked[0].RunID == "free" {
			return
		}
		if len(marked) != 0 || pass == 3 {
			t.Fatalf("pass %d marked %+v, want the free run once the held ones were passed over", pass, marked)
		}
	}
}

func TestMarkingAHistoryOfKeptRunsReadsABoundedPagePerPass(t *testing.T) {
	st := storetest.Open(t)
	retirementTeam(t, st, "ra")
	const kept = 20000
	old := time.Now().Add(-90 * 24 * time.Hour)
	retirementExec(t, st, `WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM r WHERE i < `+fmt.Sprint(kept)+`)
INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
SELECT 'ra','kept-' || i,i,'nightly','failed',?,'request',1,'gh:1','main','host','execute','account',1,CAST(? AS BIGINT) + i,'r30',30 FROM r`, []byte(`{}`), old.UnixNano())
	retirementExec(t, st, `INSERT INTO run_pins(team,run_id,pinned_by,pinned_at) SELECT team,id,'account',1 FROM runs WHERE team = 'ra'`)
	retirementRun(t, st, "ra", "free", kept+1, old.Add(time.Hour), retirementShape{})
	retirementRun(t, st, "ra", "latest", kept+2, time.Now(), retirementShape{})
	setRunRetentionDays(t, st, 30)

	read, err := store.RetirementCandidatesForTest(t.Context(), st, "ra", time.Now().Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	flagged := 0
	for _, skip := range read {
		if skip {
			flagged++
		}
	}
	if len(read) != store.RetirementMarkPageForTest || flagged != len(read) {
		t.Fatalf("one marking query returned %d runs, %d flagged kept; want a page of %d kept runs, so its LIMIT bounds what it reads", len(read), flagged, store.RetirementMarkPageForTest)
	}

	op := st.AsOperator()
	passes := kept/store.RetirementScanLimitForTest + 2
	for pass := 1; pass <= passes; pass++ {
		fromFinished, fromID, _ := store.RetirementCursorForTest(st, "ra")
		marked, err := op.MarkExpiredRuns(t.Context(), 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(marked) == 1 && marked[0].RunID == "free" {
			return
		}
		if len(marked) != 0 {
			t.Fatalf("pass %d marked %+v, want only the free run", pass, marked)
		}
		toFinished, toID, restarted := store.RetirementCursorForTest(st, "ra")
		if restarted {
			t.Fatalf("pass %d started the scan over before it reached the free run", pass)
		}
		var examined int
		if err := st.DB().QueryRow(storetest.Rebind(st, `SELECT COUNT(*) FROM runs WHERE team = 'ra' AND finished_at IS NOT NULL
AND (finished_at > ? OR (finished_at = ? AND id > ?)) AND (finished_at < ? OR (finished_at = ? AND id <= ?))`), fromFinished, fromFinished, fromID, toFinished, toFinished, toID).Scan(&examined); err != nil {
			t.Fatal(err)
		}
		if examined == 0 || examined > store.RetirementScanLimitForTest {
			t.Fatalf("pass %d moved past %d kept runs, want between 1 and %d", pass, examined, store.RetirementScanLimitForTest)
		}
	}
	t.Fatalf("the free run behind %d kept runs was not marked within %d passes", kept, passes)
}

func TestAMarkingQueryDeepInAKeptHistoryReadsOnlyItsPage(t *testing.T) {
	st := storetest.Open(t)
	retirementTeam(t, st, "ra")
	const kept, cursor = 10000, 5000
	old := time.Now().Add(-90 * 24 * time.Hour)
	retirementExec(t, st, `WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM r WHERE i < `+fmt.Sprint(kept)+`)
INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
SELECT 'ra','kept-' || i,i,'nightly','failed',?,'request',1,'gh:1','main','host','execute','account',1,CAST(? AS BIGINT) + i,'r30',30 FROM r`, []byte(`{}`), old.UnixNano())
	retirementExec(t, st, `INSERT INTO run_pins(team,run_id,pinned_by,pinned_at) SELECT team,id,'account',1 FROM runs WHERE team = 'ra'`)
	store.AnalyzeForTest(t, st)
	plan := store.RetirementCandidatePlanForTest(t, st, "ra", old.UnixNano()+cursor, fmt.Sprintf("kept-%d", cursor), time.Now().Add(-30*24*time.Hour))
	if st.Dialect() == store.DialectPostgres {
		// safety: EXPLAIN ANALYZE counts the rows each scan read and dropped; a cursor that is only a filter drops
		// every run before it.
		for _, match := range regexp.MustCompile(`Rows Removed by Filter: (\d+)`).FindAllStringSubmatch(plan, -1) {
			if removed, _ := strconv.Atoi(match[1]); removed > store.RetirementMarkPageForTest {
				t.Fatalf("a marking query %d runs into the history read and dropped %d rows, want at most a page of %d:\n%s", cursor, removed, store.RetirementMarkPageForTest, plan)
			}
		}
		if !regexp.MustCompile(`on runs r[^\n]*\n\s*Index Cond: [^\n]*finished_at >=`).MatchString(plan) {
			t.Fatalf("the marking query does not start its index scan at the cursor:\n%s", plan)
		}
		return
	}
	if !regexp.MustCompile(`SEARCH r USING [^\n]*finished_at>`).MatchString(plan) {
		t.Fatalf("the marking query does not start its index search at the cursor:\n%s", plan)
	}
}
