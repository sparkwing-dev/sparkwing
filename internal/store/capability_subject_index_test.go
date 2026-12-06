package store

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

func TestSubjectRootCapabilitiesSeekTheSubjectIndex(t *testing.T) {
	s := localRunnerStore(t)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	plan := explainLines(t, conn, `EXPLAIN QUERY PLAN `+subjectRootCapabilitiesSQL, DefaultTeam, capability.SubjectLocal, localRunnerSubject)

	if !strings.Contains(plan, "idx_capabilities_subject_root (team=? AND subject_kind=? AND subject_id=?)") || strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("root capability lookup plan = %q, want a seek on idx_capabilities_subject_root in its own order", plan)
	}
}
