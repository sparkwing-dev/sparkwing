package controller_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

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
	if err := teststore.SQL(t, s).QueryRow(`SELECT
(SELECT COUNT(*) FROM runs WHERE id LIKE 'free-%'),
(SELECT COUNT(*) FROM runs WHERE id LIKE 'held-%'),
(SELECT COUNT(*) FROM run_retirements WHERE run_id LIKE 'held-%' AND attempts > 0 AND next_at > ?)`, time.Now().UnixNano()).Scan(&free, &held, &backedOff); err != nil {
		t.Fatal(err)
	}
	if free != 0 {
		t.Fatalf("%d runs with no local directory are still kept behind runs whose directory cannot be removed", free)
	}
	if held != stuck || backedOff != stuck {
		t.Fatalf("%d held runs remain and %d of them back off, want all %d", held, backedOff, stuck)
	}
}
