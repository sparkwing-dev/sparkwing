package store

import (
	"strings"
	"testing"
)

func TestJobBlobReadSeeksDigestWithinRepository(t *testing.T) {
	s := newTestStore(t)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	plan := explainLines(t, conn, "EXPLAIN QUERY PLAN "+jobBlobCandidatesSQL, DefaultTeam, "repo", "digest",
		"run", "job", "ci", 1, `["main"]`, true, false, "parent", `[{"pipeline":"build","job":"prepare"}]`, DefaultTeam, DefaultTeam)
	for _, seek := range []string{
		"idx_blob_records_digest (team=? AND digest=? AND repo_key=?)",
		"idx_blob_records_manifest (team=? AND manifest_digest=? AND repo_key=?)",
		"idx_blob_members_member (team=? AND member_digest=?)",
		"(team=? AND pipeline=?)",
	} {
		if !strings.Contains(plan, seek) {
			t.Errorf("job blob lookup lacks %s:\n%s", seek, plan)
		}
	}
	for _, pins := range []string{"pinned_jobs", "retained_runs"} {
		if strings.Count(plan, "MATERIALIZE "+pins) != 1 {
			t.Errorf("job blob lookup must build %s once across all digest lookups:\n%s", pins, plan)
		}
	}
}
