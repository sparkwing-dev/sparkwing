package controller

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestRunPagePushedFiltersSelectExactlyWhatTheGoFilterSelects(t *testing.T) {
	server, _ := engineRuntimeStore(t)
	st := server.Store
	engineSQL(t, st, `UPDATE runs SET git_sha='0123456789abcdef0123456789abcdef01234567' WHERE team='a' AND id='run'`)
	base := time.Unix(1_700_000_000, 0).UTC()
	at := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }
	finished := func(seconds int) *time.Time { v := at(seconds); return &v }
	runs := []filterRun{
		{id: "r1", pipeline: "ci", status: "success", branch: "main", sha: "abc123", repo: "acme/repo", started: at(0), finished: finished(10)},
		{id: "r2", pipeline: "deploy", status: "failed", branch: "release", sha: "ABC999", repo: "acme/web", started: at(5), finished: finished(5)},
		{id: "r3", pipeline: "ci", status: "running", branch: "main", sha: "def456", repo: "user@acme/repo", started: at(10), parent: "r1"},
		{id: "r4", pipeline: "ci", status: "pending", parent: "r1"},
		{id: "r5", pipeline: "ci", status: "success", branch: "feature", sha: "Kab12", repo: "acme/repo", started: at(-1), finished: finished(20)},
		{id: "r6", pipeline: "deploy", status: "cancelled", branch: "main", sha: "abc1", repo: "https://user@github.com/acme/api?x#y", started: at(20), finished: finished(30)},
	}
	for _, r := range runs {
		run := store.Run{}
		run.ID, run.Pipeline, run.Status, run.GitBranch, run.GitSHA, run.DeclaredRepo, run.ParentRunID = r.id, r.pipeline, r.status, r.branch, r.sha, r.repo, r.parent
		run.CreatedAt, run.StartedAt, run.FinishedAt = base, r.started, r.finished
		if err := teststore.SeedRun(st, t.Context(), "a", run); err != nil {
			t.Fatal(err)
		}
		if r.parent != "" {
			lineage, err := json.Marshal(runspec.Lineage{ParentRunID: r.parent})
			if err != nil {
				t.Fatal(err)
			}
			engineSQL(t, st, `UPDATE runs SET lineage_json=? WHERE team='a' AND id=?`, lineage, r.id)
		}
	}
	tenant, a := runPageMember(t, st)
	page := func(q store.RunPageQuery, match func(store.RunView) bool) []string {
		t.Helper()
		q.Limit = 50
		got, err := tenant.ListRunPage(t.Context(), a, q, match)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, view := range got.Views {
			ids = append(ids, view.Snapshot.Run.ID)
		}
		return ids
	}
	all := func(store.RunView) bool { return true }
	for _, tc := range []struct {
		query        controllerwire.RunQuery
		sqlKeepsMore bool
	}{
		{query: controllerwire.RunQuery{}},
		{query: controllerwire.RunQuery{Pipeline: "ci"}},
		{query: controllerwire.RunQuery{Pipeline: "!ci"}},
		{query: controllerwire.RunQuery{Pipeline: "missing"}},
		{query: controllerwire.RunQuery{Branches: []string{"main", "main", "release"}}},
		{query: controllerwire.RunQuery{Pipeline: "ci", Branches: []string{"release", "main", "main"}}},
		{query: controllerwire.RunQuery{Status: "running"}},
		{query: controllerwire.RunQuery{Status: "!success"}},
		{query: controllerwire.RunQuery{Branches: []string{"main"}}},
		{query: controllerwire.RunQuery{Branches: []string{"main", "release"}}},
		{query: controllerwire.RunQuery{Branches: []string{"!main"}}},
		{query: controllerwire.RunQuery{Branches: []string{"main", "!release", "!feature"}}},
		{query: controllerwire.RunQuery{Branches: []string{"!"}}},
		{query: controllerwire.RunQuery{SHA: "abc"}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{SHA: "ABC9"}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{SHA: "kab"}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{SHA: "abc1234"}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{SHA: "!abc"}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{Repos: []string{"acme/repo"}}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{Repos: []string{"gh:1"}}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{Repos: []string{"https://github.com/acme/api"}}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{Repos: []string{"!acme/repo"}}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{Repos: []string{"acme/web", "acme/repo", "!acme/web"}}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{ParentRunID: "r1"}},
		{query: controllerwire.RunQuery{ParentRunID: "r1", RootOnly: true}},
		{query: controllerwire.RunQuery{RootOnly: true}},
		{query: controllerwire.RunQuery{StartedAfter: at(5)}},
		{query: controllerwire.RunQuery{StartedBefore: at(5)}},
		{query: controllerwire.RunQuery{StartedAfter: at(5), StartedBefore: at(5)}},
		{query: controllerwire.RunQuery{StartedAfter: at(5).Add(time.Nanosecond)}},
		{query: controllerwire.RunQuery{StartedBefore: at(-1).Add(-time.Nanosecond)}},
		{query: controllerwire.RunQuery{FinishedAfter: at(10)}},
		{query: controllerwire.RunQuery{FinishedBefore: at(5)}},
		{query: controllerwire.RunQuery{StartedAfter: time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC)}},
		{query: controllerwire.RunQuery{StartedBefore: time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC)}},
		{query: controllerwire.RunQuery{FinishedAfter: time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC)}},
		{query: controllerwire.RunQuery{AfterNumber: 3}},
		{query: controllerwire.RunQuery{AfterNumber: 2, Pipeline: "ci", Status: "!pending", Branches: []string{"main"}}},
		{query: controllerwire.RunQuery{Error: "nothing failed"}, sqlKeepsMore: true},
		{query: controllerwire.RunQuery{Search: "deploy -r6"}, sqlKeepsMore: true},
	} {
		want := page(store.RunPageQuery{Through: math.MaxInt64}, func(view store.RunView) bool { return runSelectionMatches(view, tc.query) })
		if got := page(runPageQuery(tc.query, math.MaxInt64), func(view store.RunView) bool { return runSelectionMatches(view, tc.query) }); !reflect.DeepEqual(got, want) {
			t.Errorf("%+v: pushed filters select %v, the Go filter alone %v", tc.query, got, want)
		}
		candidates := page(runPageQuery(tc.query, math.MaxInt64), all)
		for _, id := range want {
			if !slices.Contains(candidates, id) {
				t.Errorf("%+v: SQL dropped %s, which the Go filter keeps: candidates %v", tc.query, id, candidates)
			}
		}
		if !tc.sqlKeepsMore && !reflect.DeepEqual(candidates, want) {
			t.Errorf("%+v: SQL loads %v, want exactly %v", tc.query, candidates, want)
		}
		if tc.query.MatchesFailureText() {
			continue
		}
		query := runPageQuery(tc.query, math.MaxInt64)
		query.Limit = 50
		summaries, err := tenant.ListRunSummaries(t.Context(), a, query, func(run store.RunListEntry) bool { return runListEntryMatches(run, tc.query) })
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, run := range summaries.Views {
			ids = append(ids, run.ID)
		}
		if !reflect.DeepEqual(ids, want) {
			t.Errorf("%+v: summary selection %v, full selection %v", tc.query, ids, want)
		}
	}
}

func TestRunListServesSummariesOnlyWhenItsFiltersReadNoFailures(t *testing.T) {
	server, tenant := engineRuntimeStore(t)
	run, err := tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	run.Request.RunID = "original"
	run.Request.Request.Agent = "build-bot"
	run.Request.Request.Actor = runspec.Actor{Kind: "user", ID: "maintainer", Display: "Maintainer"}
	run.Request.Request.PullRequest = runspec.Optional[runspec.PullRequest]{Set: true, Value: runspec.PullRequest{Number: 42}}
	run.Request.Request.Git.DefaultBranch = runspec.Optional[string]{Set: true, Value: "main"}
	run.Request.Request.Git.RepositoryName = runspec.Optional[string]{Set: true, Value: "org/build"}
	run.Request.Request.Git.App = runspec.Optional[runspec.AppFacts]{Set: true, Value: runspec.AppFacts{InstallationID: 42}}
	run.Request.Request.RequestedArgs = map[string]string{"platform": "arm64"}
	request, err := json.Marshal(run.Request)
	if err != nil {
		t.Fatal(err)
	}
	lineage := runspec.Lineage{RetryOf: "original", RetryReason: "rerun after runner restart"}
	encoded, err := json.Marshal(lineage)
	if err != nil {
		t.Fatal(err)
	}
	engineSQL(t, server.Store, `UPDATE runs SET request_json=?,lineage_json=?,retry_of='original' WHERE team='a' AND id='run'`, request, encoded)
	options, _, api := memberObservationOptions(t, server.Store, nil)
	reader, err := client.NewRunReader(options)
	if err != nil {
		t.Fatal(err)
	}
	full, err := reader.ListRuns(t.Context(), controllerwire.RunQuery{Limit: 5})
	if err != nil || len(full.Runs) != 1 || full.View != "" {
		t.Fatalf("full page: %+v %v", full, err)
	}
	summary, err := reader.ListRuns(t.Context(), controllerwire.RunQuery{Limit: 5, View: controllerwire.RunViewSummary})
	if err != nil || len(summary.Runs) != 1 || summary.View != controllerwire.RunViewSummary {
		t.Fatalf("summary page: %+v %v", summary, err)
	}
	got, want := summary.Runs[0], full.Runs[0]
	if got.ID != want.ID || got.Number != want.Number || got.Status != want.Status || !reflect.DeepEqual(got.StartedAt, want.StartedAt) ||
		!reflect.DeepEqual(got.FinishedAt, want.FinishedAt) || got.Inputs.Pipeline != want.Inputs.Pipeline || got.Inputs.Git.ForList() != want.Inputs.Git.ForList() ||
		got.Inputs.Agent != want.Inputs.Agent || !reflect.DeepEqual(got.Inputs.Lineage, want.Inputs.Lineage) {
		t.Fatalf("summary detail %+v differs from the full detail %+v in a listed field", got, want)
	}
	if !want.Inputs.ProofEligible || !want.Inputs.PullRequest.Set || want.Inputs.Actor.ID == "" || !want.Inputs.Git.DefaultBranch.Set || !want.Inputs.Git.App.Set {
		t.Fatal("full run is missing the execution facts used to check the summary")
	}
	token, err := options.Bearer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	row := func(query string) map[string]any {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/runs?limit=1"+query, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		api.Handler().ServeHTTP(w, r)
		var page struct {
			Runs []map[string]any `json:"runs"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK || len(page.Runs) != 1 {
			t.Fatalf("run list returned HTTP %d with %d rows: %v", w.Code, len(page.Runs), err)
		}
		return page.Runs[0]
	}
	assertRunSummarySubset(t, row("&view=summary"), row(""))
	if got.Inputs.Agent != "build-bot" || got.Inputs.Lineage != lineage {
		t.Fatalf("summary lost retry metadata: %+v", got.Inputs)
	}
	if len(want.Inputs.RequestedArgs) != 1 || len(got.Inputs.RequestedArgs) != 0 || len(got.Inputs.Args) != 0 || len(got.Jobs) != 0 || got.Engine != nil {
		t.Fatal("summary must exclude arguments and execution details")
	}
	for _, query := range []controllerwire.RunQuery{{Limit: 5, View: controllerwire.RunViewSummary, Error: "x"}, {Limit: 5, View: controllerwire.RunViewSummary, Search: "ci"}} {
		if _, err := reader.ListRuns(t.Context(), query); err == nil {
			t.Fatalf("summary accepted a filter on execution details: %+v", query)
		}
	}
}

func assertRunSummarySubset(t *testing.T, summary, full map[string]any) {
	t.Helper()
	for key, value := range summary {
		want, present := full[key]
		if object, ok := value.(map[string]any); ok {
			other, ok := want.(map[string]any)
			if !ok {
				t.Fatalf("summary object %q missing from full row", key)
			}
			assertRunSummarySubset(t, object, other)
		} else if !present || !reflect.DeepEqual(value, want) {
			t.Errorf("summary field %q = %v, full row = %v", key, value, want)
		}
	}
}

func TestRunListProjectionPreservesIssuedCursors(t *testing.T) {
	server, _ := engineRuntimeStore(t)
	logSearchCandidate(t, server.Store, "second", 2, "ci")
	options, _, _ := memberObservationOptions(t, server.Store, nil)
	reader, err := client.NewRunReader(options)
	if err != nil {
		t.Fatal(err)
	}
	// safety: re-encoding the v0.86.1 cursor with today's encoder would hide changes that invalidate issued cursors.
	const previous = "eyJzY29wZSI6IjM5MTM0NzVmMDA0NDc1YWE1NTdjZTdmZTZhMDhhOTAwNTdlYjJlYTg4MzMwOGI0MjBkZTEyOWE4NDIyMmVlMWYiLCJzbmFwc2hvdCI6MiwidGhyb3VnaCI6MX0"
	for _, view := range []string{"", controllerwire.RunViewSummary} {
		q := controllerwire.RunQuery{Limit: 1, View: view}
		first, err := reader.ListRuns(t.Context(), q)
		if err != nil || first.NextCursor != previous {
			t.Fatalf("view %q produced cursor %q: %v", view, first.NextCursor, err)
		}
		q.Cursor = previous
		next, err := reader.ListRuns(t.Context(), q)
		if err != nil || len(next.Runs) != 1 || next.Runs[0].ID != "run" || next.Truncated {
			t.Fatalf("view %q after old cursor: %+v, %v", view, next, err)
		}
	}
}

func TestRunListViewMustNameOneSupportedProjection(t *testing.T) {
	fixture, _ := engineRuntimeStore(t)
	options, _, server := memberObservationOptions(t, fixture.Store, nil)
	token, err := options.Bearer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		query  string
		status int
	}{
		{"view=summary", http.StatusOK},
		{"view=details", http.StatusBadRequest},
		{"view=", http.StatusBadRequest},
		{"view=summary&view=summary", http.StatusBadRequest},
		{"view=summary&error=failure", http.StatusBadRequest},
		{"view=summary&search=build", http.StatusBadRequest},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/runs?limit=1&"+test.query, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		if w.Code != test.status {
			t.Errorf("%s: got %d, want %d", test.query, w.Code, test.status)
		}
		if test.status == http.StatusOK {
			var page struct {
				View string                       `json:"view"`
				Runs []map[string]json.RawMessage `json:"runs"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || page.View != controllerwire.RunViewSummary || len(page.Runs) != 1 {
				t.Fatalf("summary response: view %q, rows %d, error %v", page.View, len(page.Runs), err)
			}
			row := page.Runs[0]
			var inputs, git map[string]json.RawMessage
			if err := json.Unmarshal(row["inputs"], &inputs); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(inputs["git"], &git); err != nil {
				t.Fatal(err)
			}
			for _, object := range []struct {
				fields  map[string]json.RawMessage
				allowed []string
			}{
				{row, []string{"id", "number", "team", "status", "state_seq", "started_at", "finished_at", "cancel_requested_at", "inputs"}},
				{inputs, []string{"pipeline", "agent", "git", "lineage"}},
				{git, []string{"repository", "ref", "sha"}},
			} {
				for key := range object.fields {
					if !slices.Contains(object.allowed, key) {
						t.Errorf("summary includes unselected field %q", key)
					}
				}
			}
		}
	}
}

type filterRun struct {
	id, pipeline, status, branch, sha, repo, parent string
	started                                         time.Time
	finished                                        *time.Time
}

func runPageMember(t *testing.T, st *store.Store) (*store.Tenant, capability.Authorized) {
	t.Helper()
	_, member, err := teststore.ProvisionCredential(t.Context(), st, capability.ProvisionSpec{Kind: capability.ProvisionMember, Team: "a", Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "member"}, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.RunsRead}})
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := st.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	return tenant, capability.Authorized{
		Principal: capability.Principal{Class: capability.CredentialBearer, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: member.Prefix}, Capability: *member},
		Target:    capability.Target{Team: "a"},
		Access:    capability.AccessRule{Credential: capability.CredentialMember, Grants: []capability.Grant{capability.RunsRead}, Binding: capability.BindNone},
	}
}

func TestRunPageCursorIgnoresAnotherTeamsMatchingRuns(t *testing.T) {
	server, _ := engineRuntimeStore(t)
	engineSQL(t, server.Store, `INSERT INTO teams(name,created_at,updated_at) VALUES ('foreign',1,1)`)
	for number := 2; number <= 4; number++ {
		engineSQL(t, server.Store, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days) SELECT 'foreign',?,?,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days FROM runs WHERE team='a' AND id='run'`, "foreign-"+strconv.Itoa(number), number)
	}
	options, _, _ := memberObservationOptions(t, server.Store, nil)
	reader, err := client.NewRunReader(options)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []controllerwire.RunQuery{{Limit: 1, Pipeline: "ci"}, {Limit: 1, Status: "running"}, {Limit: 1}} {
		for _, view := range []string{"", controllerwire.RunViewSummary} {
			query.View = view
			page, err := reader.ListRuns(t.Context(), query)
			if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != "run" || page.Truncated || page.NextCursor != "" {
				t.Fatalf("%+v: %+v %v", query, page, err)
			}
		}
	}
}
