package store_test

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type pageRun struct {
	team, id, pipeline, status string
	branch                     string
	started                    int64
}

func runPageStore(t *testing.T, runs []pageRun) (*store.Store, *store.Tenant, capability.Authorized) {
	t.Helper()
	st := storetest.Open(t)
	for _, team := range []store.Team{"a", "b"} {
		teststore.SeedTeam(t, st, team)
	}
	for _, r := range runs {
		run := store.Run{}
		run.ID, run.Pipeline, run.Status, run.GitBranch = r.id, r.pipeline, r.status, r.branch
		if r.started != 0 {
			run.StartedAt = time.Unix(0, r.started).UTC()
		}
		run.CreatedAt = time.Unix(1, 0).UTC()
		if err := teststore.SeedRun(st, t.Context(), store.Team(r.team), run); err != nil {
			t.Fatal(err)
		}
	}
	_, member, err := teststore.ProvisionCredential(t.Context(), st, capability.ProvisionSpec{Kind: capability.ProvisionMember, Team: "a", Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "member"}, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.RunsRead}})
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := st.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	return st, tenant, capability.Authorized{
		Principal: capability.Principal{Class: capability.CredentialBearer, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: member.Prefix}, Capability: *member},
		Target:    capability.Target{Team: "a"},
		Access:    capability.AccessRule{Credential: capability.CredentialMember, Grants: []capability.Grant{capability.RunsRead}, Binding: capability.BindNone},
	}
}

func pageIDs(page store.RunViewPage) []string {
	ids := []string{}
	for _, view := range page.Views {
		ids = append(ids, view.Snapshot.Run.ID)
	}
	return ids
}

func statusIs(status string) func(store.RunView) bool {
	return func(view store.RunView) bool { return string(view.Snapshot.Run.State) == status }
}

func TestRunPageReadsOnlyRunsMatchingItsStatus(t *testing.T) {
	var runs []pageRun
	for i := 1; i <= 60; i++ {
		status := "success"
		if i == 7 || i == 31 {
			status = "running"
		}
		runs = append(runs, pageRun{team: "a", id: fmt.Sprintf("run-%02d", i), pipeline: "ci", status: status, started: int64(i)})
	}
	st, tenant, a := runPageStore(t, runs)
	count := st.TestOnlyCountStatements(t)
	totalReads := 0
	unfiltered, err := tenant.ListRunPage(t.Context(), a, store.RunPageQuery{Through: math.MaxInt64, Limit: 20}, func(view store.RunView) bool {
		reads := count.Take().RunReads
		if reads == 0 {
			t.Fatalf("run %s was decoded before the preceding filter call", view.Snapshot.Run.ID)
		}
		totalReads += reads
		return view.Snapshot.Run.State == "running"
	})
	if err != nil || !reflect.DeepEqual(pageIDs(unfiltered), []string{"run-31", "run-07"}) {
		t.Fatalf("Go-only filter: %v %v", pageIDs(unfiltered), err)
	}
	perRun := totalReads / len(runs)
	if perRun < 1 {
		t.Fatal("a filter left to Go read fewer runs than history holds")
	}
	page, err := tenant.ListRunPage(t.Context(), a, store.RunPageQuery{Through: math.MaxInt64, Limit: 20, Statuses: []string{"running"}}, statusIs("running"))
	if err != nil || !reflect.DeepEqual(pageIDs(page), []string{"run-31", "run-07"}) || page.More {
		t.Fatalf("status page: %v more=%v %v", pageIDs(page), page.More, err)
	}
	if reads := count.Take().RunReads; reads != 2*perRun {
		t.Fatalf("status page made %d run reads, want %d for only the 2 running runs", reads, 2*perRun)
	}
}

type runPageReader func(*testing.T, *store.Tenant, capability.Authorized, store.RunPageQuery, func(string) bool) ([]string, bool, error)

var runPageReaders = map[string]runPageReader{
	"details": func(t *testing.T, tenant *store.Tenant, a capability.Authorized, q store.RunPageQuery, keep func(string) bool) ([]string, bool, error) {
		page, err := tenant.ListRunPage(t.Context(), a, q, func(v store.RunView) bool { return keep(v.Snapshot.Run.ID) })
		return pageIDs(page), page.More, err
	},
	"summary": func(t *testing.T, tenant *store.Tenant, a capability.Authorized, q store.RunPageQuery, keep func(string) bool) ([]string, bool, error) {
		page, err := tenant.ListRunSummaries(t.Context(), a, q, func(v store.RunListEntry) bool { return keep(v.ID) })
		var ids []string
		for _, view := range page.Views {
			ids = append(ids, view.ID)
		}
		return ids, page.More, err
	},
}

func TestRunPageSeesOnlyTheCallersTeam(t *testing.T) {
	var runs []pageRun
	for i := 1; i <= 6; i++ {
		runs = append(runs, pageRun{team: "b", id: fmt.Sprintf("b-%d", i), pipeline: []string{"ci", "deploy"}[i%2], status: "running", branch: []string{"feature", "main"}[i%2]})
	}
	runs = append(runs, pageRun{team: "a", id: "a-1", pipeline: "ci", status: "running", branch: "main"}, pageRun{team: "a", id: "a-2", pipeline: "deploy", status: "running", branch: "feature"})
	for name, read := range runPageReaders {
		t.Run(name, func(t *testing.T) {
			st, tenant, a := runPageStore(t, runs)
			match := func(string) bool { return true }
			for _, tc := range []struct {
				q    store.RunPageQuery
				id   string
				more bool
			}{
				{store.RunPageQuery{Through: math.MaxInt64, Limit: 1, Pipelines: []string{"ci"}}, "a-1", false},
				{store.RunPageQuery{Through: math.MaxInt64, Limit: 1, Branches: []string{"feature"}}, "a-2", false},
				{store.RunPageQuery{Through: math.MaxInt64, Limit: 1, Statuses: []string{"running"}, ExcludePipelines: []string{"deploy"}}, "a-1", false},
				{store.RunPageQuery{Through: math.MaxInt64, Limit: 1, Pipelines: []string{"ci"}, Branches: []string{"main"}}, "a-1", false},
				{store.RunPageQuery{Through: math.MaxInt64, Limit: 1, Branches: []string{"main", "feature"}}, "a-2", true},
				{store.RunPageQuery{Through: 6, Limit: 1, Pipelines: []string{"ci"}}, "a-1", false},
				{store.RunPageQuery{Through: math.MaxInt64, Limit: 1}, "a-2", true},
				{store.RunPageQuery{Through: 1, Limit: 1}, "a-1", false},
			} {
				ids, more, err := read(t, tenant, a, tc.q, match)
				if err != nil || !slices.Equal(ids, []string{tc.id}) || more != tc.more {
					t.Errorf("%+v: %v more=%v %v", tc.q, ids, more, err)
				}
			}
			teststore.RevokeCredential(t, t.Context(), st, a.Principal.Authority.ID)
			ids, more, err := read(t, tenant, a, store.RunPageQuery{Through: math.MaxInt64, Limit: 5}, match)
			var refusal *apierr.Error
			if !errors.As(err, &refusal) || refusal.Code != hosterr.Unauthenticated || refusal.Message != "authority has ended" || len(ids) != 0 || more {
				t.Fatalf("revoked authority read %v more=%v %v", ids, more, err)
			}
		})
	}
}

func TestRunPageRefusesAuthorityNarrowerThanTheTeam(t *testing.T) {
	_, tenant, a := runPageStore(t, []pageRun{{team: "a", id: "a-1", pipeline: "ci", status: "running"}})
	bound := a
	bound.Principal.Capability.Binding = capability.Binding{Kind: capability.BindingRun, RunID: "a-1"}
	foreign := a
	foreign.Target.Team = "b"
	rule := a
	rule.Access.Binding = capability.BindRun
	for view, read := range runPageReaders {
		for name, authority := range map[string]capability.Authorized{"run-bound capability": bound, "other team": foreign, "run binding rule": rule} {
			ids, _, err := read(t, tenant, authority, store.RunPageQuery{Through: math.MaxInt64, Limit: 5}, func(string) bool { return true })
			if err == nil || len(ids) != 0 {
				t.Fatalf("%s %s read %v: %v", view, name, ids, err)
			}
		}
	}
}

func TestRunListOrderMatchesCoalescedStartIncludingNeverStartedRuns(t *testing.T) {
	runs := []pageRun{
		{team: "a", id: "p-2", pipeline: "ci", status: "pending"},
		{team: "a", id: "s-b", pipeline: "ci", status: "success", started: 200},
		{team: "a", id: "p-1", pipeline: "ci", status: "pending"},
		{team: "a", id: "s-a", pipeline: "ci", status: "success", started: 200},
		{team: "a", id: "s-c", pipeline: "ci", status: "success", started: 100},
		{team: "a", id: "p-3", pipeline: "ci", status: "pending"},
		{team: "a", id: "s-d", pipeline: "ci", status: "success", started: 300},
	}
	st, tenant, _ := runPageStore(t, runs)
	coalesced := func(direction, cursor string, args ...any) []string {
		t.Helper()
		rows, err := teststore.SQL(t, st).QueryContext(t.Context(), storetest.Rebind(st, `SELECT id FROM runs WHERE team='a'`+cursor+` ORDER BY COALESCE(started_at,0) `+direction+`, id `+direction), args...)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := rows.Close(); err != nil {
				t.Error(err)
			}
		}()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	listed := func(f store.RunFilter) []string {
		t.Helper()
		got, err := tenant.ListRuns(t.Context(), f)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, run := range got {
			ids = append(ids, run.ID)
		}
		return ids
	}
	want := coalesced("DESC", "")
	if got := listed(store.RunFilter{Limit: 50}); !reflect.DeepEqual(got, want) {
		t.Fatalf("newest first: got %v, want %v", got, want)
	}
	var paged []string
	f := store.RunFilter{Limit: 2}
	for range runs {
		page, err := tenant.ListRuns(t.Context(), f)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, run := range page {
			paged = append(paged, run.ID)
		}
		last := page[len(page)-1]
		f.AfterStartedAt, f.AfterID = store.RunCursorKey(last.StartedAt), last.ID
	}
	if !reflect.DeepEqual(paged, want) {
		t.Fatalf("after-cursor pages: got %v, want %v", paged, want)
	}
	for _, at := range []struct {
		id      string
		started int64
	}{{"s-c", 100}, {"p-2", 0}, {"s-a", 200}} {
		cursor, args := " AND (started_at > ? OR (started_at = ? AND id > ?))", []any{at.started, at.started, at.id}
		if at.started == 0 {
			cursor, args = " AND (started_at > 0 OR (COALESCE(started_at,0) <= 0 AND id > ?))", []any{at.id}
		}
		newer := coalesced("ASC", cursor, args...)
		slices.Reverse(newer)
		if got := listed(store.RunFilter{Limit: 50, BeforeStartedAt: at.started, BeforeID: at.id}); !reflect.DeepEqual(got, newer) {
			t.Fatalf("before %s: got %v, want %v", at.id, got, newer)
		}
	}
}

func TestRunPageReleasesTheStoreBetweenBatchesOfAGoFilteredWalk(t *testing.T) {
	var runs []pageRun
	for i := 1; i <= 250; i++ {
		runs = append(runs, pageRun{team: "a", id: fmt.Sprintf("run-%03d", i), pipeline: "ci", status: "success", started: int64(i)})
	}
	st, tenant, a := runPageStore(t, runs)
	count := st.TestOnlyCountStatements(t)
	page, err := tenant.ListRunPage(t.Context(), a, store.RunPageQuery{Through: math.MaxInt64, Limit: 20}, func(store.RunView) bool { return false })
	if err != nil || len(page.Views) != 0 || page.More {
		t.Fatalf("walk with no matches: %v more=%v %v", pageIDs(page), page.More, err)
	}
	// safety: batches of 21, the page plus its lookahead, each read in a snapshot of its own: 12 for 250 runs.
	if got := count.Take(); got.ReadTransactions != 12 || got.RunReads < 250 {
		t.Fatalf("walk took %d read transactions and %d run reads, want 12 and 250", got.ReadTransactions, got.RunReads)
	}
}

func TestRunPageStopsAtTheFirstBatchAfterARevocation(t *testing.T) {
	var runs []pageRun
	for i := 1; i <= 10; i++ {
		runs = append(runs, pageRun{team: "a", id: fmt.Sprintf("run-%02d", i), pipeline: "ci", status: "success", started: int64(i)})
	}
	for name, read := range runPageReaders {
		t.Run(name, func(t *testing.T) {
			st, tenant, a := runPageStore(t, runs)
			if st.Dialect() != store.DialectPostgres {
				t.Skip("revoking during a batch needs a second connection, which SQLite's single connection cannot give")
			}
			var seen []string
			ids, _, err := read(t, tenant, a, store.RunPageQuery{Through: math.MaxInt64, Limit: 1}, func(id string) bool {
				if len(seen) == 0 {
					teststore.RevokeCredential(t, t.Context(), st, a.Principal.Authority.ID)
				}
				seen = append(seen, id)
				return false
			})
			var refusal *apierr.Error
			if !errors.As(err, &refusal) || refusal.Code != hosterr.Unauthenticated || refusal.Message != "authority has ended" || len(ids) != 0 || !reflect.DeepEqual(seen, []string{"run-10", "run-09"}) {
				t.Fatalf("revoked walk read %v and returned %v: %v", seen, ids, err)
			}
		})
	}
}

func TestRunPageLeavesOversizedListsToTheCallersMatch(t *testing.T) {
	st, tenant, a := runPageStore(t, nil)
	for i, branch := range []string{"main", "other"} {
		run := store.Run{}
		run.ID, run.Pipeline, run.Status, run.GitBranch, run.DeclaredRepo = "run-"+branch, "ci", "success", branch, "acme/"+branch
		run.CreatedAt, run.StartedAt = time.Unix(1, 0).UTC(), time.Unix(int64(i+1), 0).UTC()
		if err := teststore.SeedRun(st, t.Context(), "a", run); err != nil {
			t.Fatal(err)
		}
	}
	list := func(n int, keep string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("absent-%d", i)
		}
		out[n/2] = keep
		return out
	}
	all := func(store.RunView) bool { return true }
	pushed, err := tenant.ListRunPage(t.Context(), a, store.RunPageQuery{Through: math.MaxInt64, Limit: 5, Branches: list(10, "main"), Repos: list(10, "acme/main")}, all)
	if err != nil || !reflect.DeepEqual(pageIDs(pushed), []string{"run-main"}) {
		t.Fatalf("short lists in SQL: %v %v", pageIDs(pushed), err)
	}
	// safety: 70,000 values bound once, or 140,000 for repositories, exceed both SQLite's 32,766 and PostgreSQL's
	// 65,535 parameters; such a list is left to the caller's match, so every run is still a candidate.
	oversized, err := tenant.ListRunPage(t.Context(), a, store.RunPageQuery{Through: math.MaxInt64, Limit: 5, Branches: list(70000, "main"), Repos: list(70000, "acme/main"), ExcludeBranches: list(70000, "x"), ExcludeRepos: list(70000, "y")}, all)
	if err != nil || !reflect.DeepEqual(pageIDs(oversized), []string{"run-other", "run-main"}) {
		t.Fatalf("oversized lists: %v %v", pageIDs(oversized), err)
	}
}

func TestRunSummaryPagesReadOneSetOfRunRowsPerBatch(t *testing.T) {
	var runs []pageRun
	for i := 0; i < 201; i++ {
		runs = append(runs, pageRun{team: "a", id: fmt.Sprintf("run-%03d", i), pipeline: "build", status: "running", started: int64(i + 1)})
	}
	st, tenant, a := runPageStore(t, runs)
	if err := teststore.SeedNode(st, t.Context(), store.Node{RunID: "run-200", NodeID: "compile", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	q := store.RunPageQuery{Through: math.MaxInt64, Limit: 1}
	full, err := tenant.ListRunPage(t.Context(), a, q, func(store.RunView) bool { return true })
	if err != nil || len(full.Views) != 1 || len(full.Views[0].Snapshot.Nodes) == 0 {
		t.Fatalf("expected a run with jobs: %v", err)
	}
	count := st.TestOnlyCountQueries(t)
	for _, tc := range []struct{ limit, batches int }{{1, 1}, {20, 1}, {200, 3}} {
		q.Limit = tc.limit
		page, err := tenant.ListRunSummaries(t.Context(), a, q, func(store.RunListEntry) bool { return true })
		if err != nil || len(page.Views) != q.Limit || !page.More || page.Newest != full.Newest {
			t.Fatalf("limit %d: %d views, more=%t newest=%d: %v", q.Limit, len(page.Views), page.More, page.Newest, err)
		}
		_, queries := count.TakeQueries()
		dataQueries := 0
		for _, query := range queries {
			sql := " " + strings.Join(strings.Fields(strings.ToLower(query)), " ") + " "
			for _, detail := range []string{"request_json", "lineage_json", "spec_json", "plan_json", " nodes ", " events ", " node_attempts ", " triggers "} {
				if strings.Contains(sql, detail) {
					t.Fatalf("summary read %q in %s", detail, query)
				}
			}
			if !strings.HasPrefix(sql, " begin ") && sql != " commit " && !strings.Contains(sql, " from sparkwing_schema_version ") && !strings.Contains(sql, " from capabilities ") &&
				!strings.Contains(sql, " from memberships ") && !strings.Contains(sql, " from sessions ") {
				dataQueries++
			}
		}
		if dataQueries != 1+tc.batches {
			t.Fatalf("limit %d used %d data queries, want one number boundary and %d batches", tc.limit, dataQueries, tc.batches)
		}
		for i, entry := range page.Views {
			if entry.ID != fmt.Sprintf("run-%03d", 200-i) || entry.Number != int64(201-i) || entry.Status != "running" || entry.InputPipeline != "build" || entry.StartedAt == nil || entry.StartedAt.UnixNano() != int64(201-i) {
				t.Fatalf("limit %d entry %d: %+v", tc.limit, i, entry)
			}
		}
	}
}

func TestRunSummaryPageDoesNotDecodeExecutionDocuments(t *testing.T) {
	st, tenant, a := runPageStore(t, []pageRun{{team: "a", id: "build-1", pipeline: "build", status: "success", started: 1}})
	if _, err := teststore.Exec(t.Context(), st, `UPDATE runs SET sealed_at=1, spec_json=?, spec_hash='spec', plan_json=?, plan_hash='plan' WHERE id=?`, []byte("unreadable"), []byte("unreadable"), "build-1"); err != nil {
		t.Fatal(err)
	}
	q := store.RunPageQuery{Through: math.MaxInt64, Limit: 10}
	if _, err := tenant.ListRunPage(t.Context(), a, q, func(store.RunView) bool { return true }); err == nil {
		t.Fatal("full page accepted an unreadable spec")
	}
	summary, err := tenant.ListRunSummaries(t.Context(), a, q, func(store.RunListEntry) bool { return true })
	if err != nil || len(summary.Views) != 1 || summary.Views[0].ID != "build-1" {
		t.Fatalf("summary: %+v, %v", summary, err)
	}
}

func TestRunSummaryChecksTheTeamInItsStoredInputs(t *testing.T) {
	st, tenant, a := runPageStore(t, []pageRun{{team: "a", id: "build-1", pipeline: "build", status: "pending"}})
	if _, err := teststore.Exec(t.Context(), st, `UPDATE runs SET list_inputs_json=? WHERE team=? AND id=?`,
		[]byte(`{"run_id":"build-1","request":{"team":"b","pipeline":"build"}}`), "a", "build-1"); err != nil {
		t.Fatal(err)
	}
	page, err := tenant.ListRunSummaries(t.Context(), a, store.RunPageQuery{Through: math.MaxInt64, Limit: 1}, func(store.RunListEntry) bool { return true })
	var typed *apierr.Error
	if !errors.As(err, &typed) || typed.Code != hosterr.IntegrityFailure || len(page.Views) != 0 {
		t.Fatalf("mismatched team returned %d rows and error %v", len(page.Views), err)
	}
}

func TestRunSummaryExcludesRetiringRuns(t *testing.T) {
	st, tenant, a := runPageStore(t, []pageRun{
		{team: "a", id: "retiring", pipeline: "ci", status: "running"},
		{team: "a", id: "active", pipeline: "ci", status: "running"},
	})
	if _, err := teststore.Exec(t.Context(), st, `INSERT INTO run_retirements(team,run_id,reason,marked_at,next_at) VALUES ('a','retiring','max_age_days',1,1)`); err != nil {
		t.Fatal(err)
	}
	for _, pipelines := range [][]string{nil, {"ci"}, {"ci", "deploy"}} {
		q := store.RunPageQuery{Through: math.MaxInt64, Limit: 5, Pipelines: pipelines}
		ids, more, err := runPageReaders["summary"](t, tenant, a, q, func(string) bool { return true })
		if err != nil || more || !slices.Equal(ids, []string{"active"}) {
			t.Errorf("pipelines %v: got %v, more=%v, error=%v", pipelines, ids, more, err)
		}
	}
}

func TestRunSummaryPagesAcrossMergedBranches(t *testing.T) {
	var runs []pageRun
	for i := range 240 {
		branch := []string{"main", "feature", "unselected"}[i%3]
		runs = append(runs, pageRun{team: "a", id: fmt.Sprintf("run-%03d", i), pipeline: "ci", branch: branch, status: "running"})
	}
	_, tenant, a := runPageStore(t, runs)
	q := store.RunPageQuery{Through: math.MaxInt64, Limit: 120, Pipelines: []string{"ci"}, Branches: []string{"main", "feature", "main"}}
	var got []string
	for _, more := range []bool{true, false} {
		page, err := tenant.ListRunSummaries(t.Context(), a, q, func(store.RunListEntry) bool { return true })
		if err != nil || page.More != more || len(page.Views) == 0 {
			t.Fatalf("through %d: got %d runs, more=%v, error=%v", q.Through, len(page.Views), page.More, err)
		}
		for _, entry := range page.Views {
			got = append(got, entry.ID)
			q.Through = entry.Number - 1
		}
	}
	var want []string
	for i := 239; i >= 0; i-- {
		if i%3 != 2 {
			want = append(want, fmt.Sprintf("run-%03d", i))
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("merged pages: got %v, want %v", got, want)
	}
}

func TestRunSummarySanitizesStoredRepositoryDisplay(t *testing.T) {
	st, tenant, a := runPageStore(t, []pageRun{{team: "a", id: "build-1", pipeline: "build", status: "pending"}})
	if _, err := teststore.Exec(t.Context(), st, `UPDATE runs SET list_inputs_json=? WHERE team=? AND id=?`,
		[]byte(`{"run_id":"build-1","request":{"team":"a","pipeline":"build","git":{"repository":{"key":"gh:1","display":"https://example.com/repo?private=1"}}}}`), "a", "build-1"); err != nil {
		t.Fatal(err)
	}
	page, err := tenant.ListRunSummaries(t.Context(), a, store.RunPageQuery{Through: math.MaxInt64, Limit: 1}, func(store.RunListEntry) bool { return true })
	if err != nil || len(page.Views) != 1 || page.Views[0].Git.Repository.Display != "https://example.com/repo" {
		t.Fatalf("listing repository: %+v, %v", page, err)
	}
}
