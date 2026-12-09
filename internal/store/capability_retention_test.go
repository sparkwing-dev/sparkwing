package store_test

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestCapabilityRetentionKeepsParentsAndHonorsBothDeadlines(t *testing.T) {
	for name, target := range map[string]func(*testing.T) *storetest.Target{"sqlite": storetest.NewSQLite, "postgres": storetest.NewPostgres} {
		t.Run(name, func(t *testing.T) {
			s := target(t).Open(t)
			now := time.Unix(1_800_000_000, 0)
			s.SetTestClock(t, func() time.Time { return now })
			cutoff := now.Add(-7 * 24 * time.Hour).UnixNano()
			later := cutoff + 1
			for _, row := range []struct {
				prefix                                 string
				expires, revoked, parentKind, parentID any
			}{
				{"a-parent", cutoff, nil, nil, nil},
				{"a-permanent", nil, nil, nil, nil},
				{"b-expired", cutoff, nil, nil, nil},
				{"b-grace", later, nil, nil, nil},
				{"c-revoked", nil, cutoff, nil, nil},
				{"d-both", later, cutoff - 1, nil, nil},
				{"e-child", cutoff - 2, later, "capability", "a-parent"},
				{"f-current", later, later, nil, nil},
				{"g-permanent", nil, nil, nil, nil},
			} {
				_, err := s.DB().ExecContext(t.Context(), storetest.Rebind(s, `INSERT INTO capabilities
(digest,prefix,subject_kind,subject_id,audience,grants,issuance,authority_version,authority_json,bind_kind,reserved_pools,created_at,expires_at,revoked_at,created_by,parent_kind,parent_id)
VALUES (?,?,'service','worker','controller',?,'delegate',1,?,'none',?,1,?,?,'test',?,?)`),
					row.prefix, row.prefix, []byte("[]"), []byte("{}"), []byte("[]"), row.expires, row.revoked, row.parentKind, row.parentID)
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, pass := range []struct {
				count     int64
				remaining []string
			}{
				{2, []string{"a-parent", "a-permanent", "b-grace", "d-both", "e-child", "f-current", "g-permanent"}},
				{2, []string{"a-parent", "a-permanent", "b-grace", "f-current", "g-permanent"}},
				{1, []string{"a-permanent", "b-grace", "f-current", "g-permanent"}},
				{0, []string{"a-permanent", "b-grace", "f-current", "g-permanent"}},
			} {
				result, err := s.AsOperator().MaintainRetention(t.Context(), store.RetentionRequest{Limit: 2})
				if err != nil || result.Capabilities != pass.count {
					t.Fatalf("removed %d capabilities, want %d: %v", result.Capabilities, pass.count, err)
				}
				if got := column(t, s.DB(), `SELECT prefix FROM capabilities ORDER BY prefix`); !slices.Equal(got, pass.remaining) {
					t.Fatalf("remaining capabilities %v, want %v", got, pass.remaining)
				}
			}
		})
	}
}

func TestSQLiteCapabilityRetentionUsesCoveringIndexesAtTheBatchThreshold(t *testing.T) {
	var probe, deletion string
	trace := &store.StatementTrace{BeforeStatement: func(q string) {
		if strings.HasPrefix(q, "SELECT EXISTS (SELECT 1 FROM capabilities INDEXED BY") {
			probe = q
		}
		if strings.HasPrefix(q, "DELETE FROM capabilities") {
			deletion = q
		}
	}}
	s := store.OpenTracedSQLiteForTest(t, storetest.NewSQLite(t).Path(), trace)
	trace.Enabled.Store(true)
	insert := func(first, last int) {
		t.Helper()
		_, err := s.DB().ExecContext(t.Context(), `WITH RECURSIVE keys(n) AS (VALUES (?) UNION ALL SELECT n+1 FROM keys WHERE n<?)
INSERT INTO capabilities(digest,prefix,subject_kind,subject_id,audience,grants,issuance,authority_version,authority_json,bind_kind,reserved_pools,created_at,expires_at,created_by)
SELECT printf('d%02d',n),printf('p%02d',n),'service','worker','controller',X'5B5D','delegate',1,X'7B7D','none',X'5B5D',1,CASE WHEN n>3 THEN 100-n END,'test' FROM keys`, first, last)
		if err != nil {
			t.Fatal(err)
		}
	}
	explain := func(query string, args ...any) string {
		t.Helper()
		var details []string
		for _, row := range rows(t, s.DB(), "EXPLAIN QUERY PLAN "+query, args...) {
			details = append(details, row[3])
		}
		return strings.Join(details, "\n")
	}
	for _, pass := range []struct {
		first, last, limit int
		removed            int64
		next               string
		index              string
	}{
		{0, 0, 2, 0, "", "SEARCH c USING COVERING INDEX idx_capabilities_retention (<expr><?)"},
		{1, 19, 2, 2, "p06", "SEARCH c USING COVERING INDEX idx_capabilities_retention (<expr><?)"},
		{20, 22, 2, 2, "p08", "SCAN c USING COVERING INDEX idx_capabilities_retention_prefix"},
		{0, 0, math.MaxInt, 15, "", "SEARCH c USING COVERING INDEX idx_capabilities_retention (<expr><?)"},
	} {
		if pass.first != 0 {
			insert(pass.first, pass.last)
		}
		probe, deletion = "", ""
		result, err := s.AsOperator().MaintainRetention(t.Context(), store.RetentionRequest{Limit: pass.limit})
		if err != nil || result.Capabilities != pass.removed {
			t.Fatalf("retention removed %d capabilities, want %d: %v", result.Capabilities, pass.removed, err)
		}
		if plan := explain(probe, 200, 16); !strings.Contains(plan, "idx_capabilities_retention (<expr><?)") {
			t.Fatalf("backlog probe missed the deadline range:\n%s", plan)
		}
		plan := explain(deletion, 200, pass.limit)
		if !strings.Contains(plan, pass.index) || !strings.Contains(plan, "idx_capabilities_parent (parent_kind=? AND parent_id=?)") {
			t.Errorf("retention plan lacks %s or the parent lookup:\n%s", pass.index, plan)
		}
		if strings.Contains(pass.index, "_prefix") && strings.Contains(plan, "TEMP B-TREE FOR ORDER BY") {
			t.Errorf("prefix scan sorted the backlog:\n%s", plan)
		}
		var next string
		if err := s.DB().QueryRowContext(t.Context(), `SELECT COALESCE(MIN(prefix),'') FROM capabilities WHERE expires_at IS NOT NULL`).Scan(&next); err != nil || next != pass.next {
			t.Fatalf("next due prefix %q, want %q: %v", next, pass.next, err)
		}
	}
}
