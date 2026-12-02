package controller_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestRunsWhoseLocalDirectoryCannotBeRemovedBackOffWithoutStallingOthers(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove a directory from a read-only parent")
	}
	s, srv := storageRetentionServer(t, false)
	runs := paths.PathsAt(t.TempDir())
	srv.WithDashboard(controller.Dashboard{Local: true, Paths: runs})
	old := time.Now().Add(-120 * 24 * time.Hour)
	stuck := 105
	for i := range stuck + 5 {
		id := fmt.Sprintf("held-%03d", i)
		if i >= stuck {
			id = fmt.Sprintf("free-%d", i-stuck)
		}
		if _, err := teststore.SQL(t, s).Exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days) VALUES (?,?,?,'fixture','failed',?,'fixture',1,'gh:1','host','execute','fixture',?,?,'r30',30)`, store.DefaultTeam, id, 100+i, []byte(`{}`), old.UnixNano(), old.Add(time.Duration(i)).UnixNano()); err != nil {
			t.Fatal(err)
		}
		if i < stuck {
			if err := os.MkdirAll(filepath.Join(runs.RunDir(id), "logs"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	// safety: a read-only runs directory makes every held run's directory impossible to remove.
	if err := os.Chmod(runs.RunsDir(), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(runs.RunsDir(), 0o755) })
	if err := s.AsOperator().WriteStorageSettings(t.Context(), teststore.OperatorAuthorized(t, s, ""), store.StorageSettings{RunRetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	more := true
	for pass := 0; more && pass < 20; pass++ {
		more = srv.RetireRuns(t.Context())
	}
	if more {
		t.Fatal("run retention still reports more work every pass while every remaining run waits out a backoff")
	}
	var free, held, backedOff int
	// safety: next_at is set from the store's clock, which the fixture pins, so a backoff is judged against that clock;
	// the wall clock moves past a short backoff whenever the test runs slowly.
	if err := teststore.SQL(t, s).QueryRow(`SELECT
(SELECT COUNT(*) FROM runs WHERE id LIKE 'free-%'),
(SELECT COUNT(*) FROM runs WHERE id LIKE 'held-%'),
(SELECT COUNT(*) FROM run_retirements WHERE run_id LIKE 'held-%' AND attempts > 0 AND next_at > ?)`, teststore.Now(s).UnixNano()).Scan(&free, &held, &backedOff); err != nil {
		t.Fatal(err)
	}
	if free != 0 {
		t.Fatalf("%d runs with no local directory are still kept behind runs whose directory cannot be removed", free)
	}
	if held != stuck || backedOff != stuck {
		t.Fatalf("%d held runs remain and %d of them back off, want all %d", held, backedOff, stuck)
	}
}

func TestMarkedRunsDrainEvenWhenEachPassOutlastsItsBudget(t *testing.T) {
	s, srv := storageRetentionServer(t, false)
	old := time.Now().Add(-120 * 24 * time.Hour)
	for i := range 4 {
		if _, err := teststore.SQL(t, s).Exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days) VALUES (?,?,?,'fixture','failed',?,'fixture',1,'gh:1','host','execute','fixture',?,?,'r30',30)`, store.DefaultTeam, fmt.Sprintf("slow-%d", i), 10+i, []byte(`{}`), old.UnixNano(), old.Add(time.Duration(i)).UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	// safety: every reading of the clock lands a second later, so each pass has spent its whole budget before it
	// steps a single run, as when marking or listing is slow.
	var ticks time.Duration
	srv.SetRetirementClockForTest(func() time.Time { ticks += time.Second; return old.Add(ticks) })
	if err := s.AsOperator().WriteStorageSettings(t.Context(), teststore.OperatorAuthorized(t, s, ""), store.StorageSettings{RunRetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	remaining := func() (runs, marked int) {
		if err := teststore.SQL(t, s).QueryRow(`SELECT (SELECT COUNT(*) FROM runs WHERE id <> 'latest'), (SELECT COUNT(*) FROM run_retirements)`).Scan(&runs, &marked); err != nil {
			t.Fatal(err)
		}
		return runs, marked
	}
	for pass := 0; pass < 12; pass++ {
		_, before := remaining()
		srv.RetireRuns(t.Context())
		runs, after := remaining()
		if runs == 0 {
			return
		}
		if before > 0 && after >= before {
			t.Fatalf("pass %d deleted none of %d marked runs once the pass outlasted its budget", pass, before)
		}
	}
	runs, marked := remaining()
	t.Fatalf("%d expired runs remain, %d of them marked, after twelve slow passes", runs, marked)
}

func TestRetirementReportsMoreWorkWhileARunIsPartlyDeleted(t *testing.T) {
	s, srv := storageRetentionServer(t, false)
	if _, err := teststore.SQL(t, s).Exec(`INSERT INTO log_streams(team,run_id,id,subject_kind,generation,unit_kind,prefix,retention_class,created_at,updated_at) VALUES (?,'old','stream','owner_unit',1,'plan','stream','r30',1,1)`, store.DefaultTeam); err != nil {
		t.Fatal(err)
	}
	// safety: one more log object than a step deletes, so the run needs a second step after its first.
	for i := range 101 {
		if _, err := teststore.SQL(t, s).Exec(`INSERT INTO log_slots(team,run_id,stream_id,generation,n,size,committed,object_key,created_at) VALUES (?,'old','stream',1,?,8,1,?,1)`, store.DefaultTeam, i, fmt.Sprintf("old/%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AsOperator().WriteStorageSettings(t.Context(), teststore.OperatorAuthorized(t, s, ""), store.StorageSettings{RunRetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 4; pass++ {
		more := srv.RetireRuns(t.Context())
		var runs, slots int
		if err := teststore.SQL(t, s).QueryRow(`SELECT (SELECT COUNT(*) FROM runs WHERE id = 'old'), (SELECT COUNT(*) FROM log_slots WHERE run_id = 'old')`).Scan(&runs, &slots); err != nil {
			t.Fatal(err)
		}
		if runs == 0 {
			return
		}
		if !more {
			t.Fatalf("pass %d left the run with %d log objects and reported no more work, so it would wait out the interval", pass, slots)
		}
	}
	t.Fatal("the run with 101 log objects is still stored after four passes")
}

func TestRetentionMarksNoNewRunsWhileMarkedRunsAwaitTheirStep(t *testing.T) {
	s, srv := storageRetentionServer(t, false)
	old := time.Now().Add(-120 * 24 * time.Hour)
	for i := range 5 {
		id := fmt.Sprintf("due-%d", i)
		if _, err := teststore.SQL(t, s).Exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days) VALUES (?,?,?,'fixture','failed',?,'fixture',1,'gh:1','host','execute','fixture',?,?,'r30',30)`, store.DefaultTeam, id, 10+i, []byte(`{}`), old.UnixNano(), old.UnixNano()); err != nil {
			t.Fatal(err)
		}
		if _, err := teststore.SQL(t, s).Exec(`INSERT INTO run_retirements(team,run_id,reason,marked_at,next_at) VALUES (?,?,'max_age_days',1,0)`, store.DefaultTeam, id); err != nil {
			t.Fatal(err)
		}
	}
	// safety: every clock reading lands a second later, so a pass steps one due run and runs out of budget.
	var ticks time.Duration
	srv.SetRetirementClockForTest(func() time.Time { ticks += time.Second; return old.Add(ticks) })
	if err := s.AsOperator().WriteStorageSettings(t.Context(), teststore.OperatorAuthorized(t, s, ""), store.StorageSettings{RunRetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	oldMarked := func() (marked, due int) {
		if err := teststore.SQL(t, s).QueryRow(`SELECT (SELECT COUNT(*) FROM run_retirements WHERE run_id = 'old'), (SELECT COUNT(*) FROM run_retirements WHERE run_id LIKE 'due-%')`).Scan(&marked, &due); err != nil {
			t.Fatal(err)
		}
		return marked, due
	}
	for pass := 0; pass < 10; pass++ {
		_, due := oldMarked()
		srv.RetireRuns(t.Context())
		marked, _ := oldMarked()
		if due > 1 && marked > 0 {
			t.Fatalf("pass %d marked a new run while %d marked runs still awaited their step", pass, due)
		}
	}
	var runs int
	if err := teststore.SQL(t, s).QueryRow(`SELECT COUNT(*) FROM runs WHERE id = 'old' OR id LIKE 'due-%'`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("%d expired runs remain after the backlog drained: %v", runs, err)
	}
}

func TestRetentionStopsMarkingWhileLogObjectDeletesKeepFailing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete a file from a read-only directory")
	}
	s, srv := storageRetentionServer(t, false)
	objectDirectory := t.TempDir()
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: objectDirectory, Endpoint: "http://local", SigningKey: bytes.Repeat([]byte{42}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithDataObjects(objects)
	const stuck = 300
	old := time.Now().Add(-120 * 24 * time.Hour)
	for i := range stuck {
		id := fmt.Sprintf("stuck-%03d", i)
		key := "logs/r30/teams/" + string(store.DefaultTeam) + "/runs/" + id + "/segment-1"
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days) VALUES (?,?,?,'fixture','failed',?,'fixture',1,'gh:1','host','execute','fixture',?,?,'r30',30)`, []any{store.DefaultTeam, id, 10 + i, []byte(`{}`), old.UnixNano(), old.Add(time.Duration(i)).UnixNano()}},
			{`INSERT INTO log_streams(team,run_id,id,subject_kind,generation,unit_kind,prefix,retention_class,created_at,updated_at) VALUES (?,?,'stream','owner_unit',1,'plan','fixture','r30',1,1)`, []any{store.DefaultTeam, id}},
			{`INSERT INTO log_slots(team,run_id,stream_id,generation,n,size,committed,object_key,created_at) VALUES (?,?,'stream',1,1,3,1,?,1)`, []any{store.DefaultTeam, id, key}},
		} {
			if _, err := teststore.SQL(t, s).Exec(statement.query, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
		file := filepath.Join(objectDirectory, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("log"), 0o600); err != nil {
			t.Fatal(err)
		}
		// safety: a read-only directory makes deleting the run's log object fail, as an object storage outage would.
		if err := os.Chmod(filepath.Dir(file), 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(file), 0o755) })
	}
	if err := s.AsOperator().WriteStorageSettings(t.Context(), teststore.OperatorAuthorized(t, s, ""), store.StorageSettings{RunRetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	var history []int
	for range 12 {
		srv.RetireRuns(t.Context())
		var marked int
		if err := teststore.SQL(t, s).QueryRow(`SELECT COUNT(*) FROM run_retirements WHERE run_id LIKE 'stuck-%'`).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		history = append(history, marked)
	}
	last := history[len(history)-1]
	if last == 0 || last >= stuck || history[len(history)-5] != last {
		t.Fatalf("marked runs per pass = %v while every log object delete fails; want marking to stop well short of all %d expired runs", history, stuck)
	}
}
