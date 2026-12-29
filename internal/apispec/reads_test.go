package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/deployment/deploymenttest"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

// safety: a member read is served against its declared type below or named here with why it is not,
// so a new route cannot ship with a contract nothing compared to its handler.
var unservedReads = map[string]string{
	"/api/v1/runs/{run}/events":                                         "undocumented",
	"/api/v1/runs/{run}/events/stream":                                  "event stream",
	"/api/v1/runs/{run}/jobs/{job}/logs/stream":                         "event stream",
	"/api/v1/runs/{run}/jobs/{job}/metrics":                             "undocumented",
	"/api/v1/runs/{run}/jobs/{job}/logs/completeness":                   "undocumented",
	"/api/v1/runs/{run}/approvals/{job}":                                "undocumented",
	"/api/v1/pipelines":                                                 "undocumented",
	"/api/v1/trends":                                                    "undocumented",
	"/api/v1/storage":                                                   "undocumented",
	"/api/v1/credits":                                                   "undocumented",
	"/api/v1/credits/history":                                           "undocumented",
	"/api/v1/credits/settings":                                          "undocumented",
	"/api/v1/team/billing":                                              "undocumented",
	"/api/v1/runs/{run}/jobs/{job}/artifacts":                           "needs an object store",
	"/api/v1/runs/{run}/jobs/{job}/output":                              "needs an object store",
	"/api/v1/pipelines/{name}/latest":                                   "needs a proven run",
	"/api/v1/schedules/{schedule}":                                      "needs a repository schedule",
	"/api/v1/queue/groups/{group}":                                      "needs a held concurrency group",
	"/api/v1/runners/github":                                            "needs an external URL",
	"/api/v1/team/git-credentials/releases":                             "undocumented",
	"/api/v1/tokens/{token}":                                            "needs a team token",
	"/api/v1/secrets/{name}":                                            "needs a sealed secret",
	"/api/v1/subscriptions/{subscription}":                              "needs a subscription",
	"/api/v1/team/github-app":                                           "needs a GitHub App",
	"/api/v1/team/github-app/installations/{installation}/repositories": "needs a GitHub App",
	"/api/v1/team/github-app/triggers":                                  "needs a GitHub App",
	"/api/v1/team/github-app/automation":                                "needs a GitHub App",
	"/api/v1/team/github-app/extra-repos":                               "needs a GitHub App",
}

var readQueries = map[string]string{
	"/api/v1/runs/grep":               "?grep=x",
	"/api/v1/runs/{run}/logs/search":  "?grep=x",
	"/api/v1/sizing/explain":          "?pipeline=check",
	"/api/v1/pipelines/{name}/sizing": "?job=build",
}

// TestMemberReadsServeTheirDeclaredContract asks a real controller for every documented read a team
// member can make, before and after it has history, and compares each body with the declared type.
func TestMemberReadsServeTheirDeclaredContract(t *testing.T) {
	var srv *controller.Server
	st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"), store.WithPolicies(func(st *store.Store) (store.Policies, error) {
		srv = controller.NewDeployment(st, deploymenttest.Team(t), slog.New(slog.DiscardHandler))
		return srv.StorePolicies(), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	server := httptest.NewServer(srv.WithDashboard(controller.Dashboard{Local: true}).Handler())
	t.Cleanup(server.Close)
	token, _, err := teststore.ProvisionCredential(t.Context(), st, capability.ProvisionSpec{
		Kind: capability.ProvisionMember, AllowTeamAdmin: true, Team: string(store.DefaultTeam),
		Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "reader"}, Binding: capability.Binding{Kind: capability.BindingNone},
		Grants: []capability.Grant{capability.RunsRead, capability.LogsRead, capability.RunsWrite, capability.RunsControl, capability.TeamAdmin},
	})
	if err != nil {
		t.Fatal(err)
	}
	operations := wireOperations()
	readAll := func(t *testing.T, skip func(path string) bool) {
		for _, route := range capability.Routes() {
			member := slices.ContainsFunc(route.Access, func(a capability.AccessRule) bool {
				return a.Credential == capability.CredentialMember && slices.Contains([]capability.Grant{capability.RunsRead, capability.LogsRead, capability.TeamAdmin}, a.Grants[0])
			})
			if route.Method != http.MethodGet || !member || skip(route.Path) {
				continue
			}
			t.Run(route.Path, func(t *testing.T) {
				operation, documented := operations["GET "+route.Path]
				if !documented {
					t.Fatal("declare its response in wireOperations or name why not in unservedReads")
				}
				target := strings.NewReplacer("{run}", "run-a", "{job}", "build", "{name}", "check").Replace(route.Path)
				checkDeclaredBody(t, operation, readBody(t, server.URL+target+readQueries[route.Path], token))
			})
		}
	}
	t.Run("empty", func(t *testing.T) {
		readAll(t, func(path string) bool {
			return unservedReads[path] != "" || strings.Contains(path, "{") || path == "/api/v1/sizing/explain"
		})
	})
	seedReads(t, st)
	t.Run("populated", func(t *testing.T) {
		readAll(t, func(path string) bool { return unservedReads[path] != "" })
	})
}

func seedReads(t *testing.T, st *store.Store) {
	t.Helper()
	if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, store.Run{RunSummary: runstate.RunSummary{ID: "run-a", Pipeline: "check", Status: "success", StartedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedNode(st, t.Context(), store.Node{RunID: "run-a", NodeID: "build", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	tenant := teststore.ForTeam(t, st, store.DefaultTeam)
	for _, profile := range []struct{ pipeline, job string }{{"check", ""}, {"check", "build"}, {"no-rollup", "build"}} {
		if err := tenant.RecordProfileObservation(t.Context(), profile.pipeline, profile.job, store.ProfileObservation{Duration: time.Second, PeakMemoryBytes: 1 << 20, CPUMeasured: true}); err != nil {
			t.Fatal(err)
		}
	}
}

func readBody(t *testing.T, url, token string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d %s", res.StatusCode, body)
	}
	return body
}

// safety: the body must survive its declared type unchanged: a missing field comes
// back as its zero value and an undeclared one does not come back at all.
func checkDeclaredBody(t *testing.T, operation wireOperation, body []byte) {
	t.Helper()
	response := operation.response
	if response == nil && operation.collection != "" {
		response = reflect.TypeFor[map[string]json.RawMessage]()
	}
	if response == nil {
		t.Fatalf("declares no body and served %s", body)
	}
	declared := reflect.New(response)
	if err := json.Unmarshal(body, declared.Interface()); err != nil {
		t.Fatalf("body does not decode as %s: %v\n%s", response, err, body)
	}
	again, err := json.Marshal(declared.Interface())
	if err != nil {
		t.Fatal(err)
	}
	var served, contract map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(again, &contract); err != nil {
		t.Fatal(err)
	}
	if operation.collection != "" {
		// safety: the spec adds the paging fields to a collection's declared type.
		if _, ok := served[operation.collection].([]any); !ok {
			t.Errorf("%s is not an array: %s", operation.collection, body)
		}
		for _, field := range []string{"next_cursor", "truncated"} {
			value, ok := served[field]
			if !ok {
				t.Errorf("collection omits %s", field)
			}
			contract[field] = value
		}
	}
	if !reflect.DeepEqual(served, contract) {
		t.Fatalf("handler and declared %s differ\nserved:   %s\ndeclared: %s", response, body, again)
	}
}
