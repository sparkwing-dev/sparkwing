package store

import (
	"errors"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
)

// safety: retireExpiredRuns marks every expired run and drives each marked run to deletion, returning how many runs
// went, their event bytes, and every step's failure; a failed run stays marked while the others proceed.
func retireExpiredRuns(t *testing.T, s *Store, logs blob.LogObjectDeleter) (int, int64, error) {
	t.Helper()
	op := s.AsOperator()
	var retired int
	var released int64
	var failed error
	for {
		marked, err := op.MarkExpiredRuns(t.Context(), 100)
		if err != nil {
			return retired, released, errors.Join(failed, err)
		}
		pending, err := op.PendingRetirements(t.Context(), 100)
		if err != nil {
			return retired, released, errors.Join(failed, err)
		}
		progressed := false
		for _, run := range pending {
			for {
				progress, err := op.RetireRun(t.Context(), run, logs)
				if err != nil {
					failed = errors.Join(failed, err)
					break
				}
				if progress.Done {
					retired++
					released += progress.ReleasedBytes
					progressed = true
					break
				}
				if progress.Waiting || progress.Busy {
					break
				}
				progressed = true
			}
		}
		if len(marked) == 0 && (!progressed || failed != nil) {
			return retired, released, failed
		}
	}
}

// safety: addNewerRunOnBranch stores a successful run finished after id on the same pipeline and branch, so id falls
// outside the keep floor of its branch.
func addNewerRunOnBranch(t testing.TB, s *Store, team Team, id string) {
	t.Helper()
	result, err := s.db.Exec(rewritePh(s.dialect, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
SELECT team,?,number+100000,pipeline,'success',request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,?,'r30',30 FROM runs WHERE team=? AND id=?`), id+"-newer", time.Now().Add(time.Hour).UnixNano(), team, id)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("stored %d newer runs beside %s/%s: %v", n, team, id, err)
	}
}
