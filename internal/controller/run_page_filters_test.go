package controller

import (
	"encoding/json"
	"math"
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
		page, err := reader.ListRuns(t.Context(), query)
		if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != "run" || page.Truncated || page.NextCursor != "" {
			t.Fatalf("%+v: %+v %v", query, page, err)
		}
	}
}
