package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/deployment/deploymenttest"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

type sizingFixture struct {
	tenant   *store.Tenant
	options  client.EngineOptions
	requests []string
}

func newSizingFixture(t *testing.T, local bool) *sizingFixture {
	t.Helper()
	var srv *controller.Server
	st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"), store.WithPolicies(func(st *store.Store) (store.Policies, error) {
		srv = controller.NewDeployment(st, deploymenttest.Team(t), slog.New(slog.DiscardHandler))
		return srv.StorePolicies(), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	token, _, err := teststore.ProvisionCredential(t.Context(), st, capability.ProvisionSpec{
		Kind: capability.ProvisionMember, Team: string(store.DefaultTeam), Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "reader"},
		Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.RunsRead},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &sizingFixture{tenant: teststore.ForTeam(t, st, store.DefaultTeam)}
	handler := srv.WithDashboard(controller.Dashboard{Local: local}).Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests = append(f.requests, r.URL.Path)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.options = client.EngineOptions{URL: server.URL, Bearer: func(context.Context) (string, error) { return token, nil }}
	return f
}

func (f *sizingFixture) observe(t *testing.T, pipeline, job string, cores float64, memory int64, runs int) {
	t.Helper()
	for range runs {
		if err := f.tenant.RecordProfileObservation(t.Context(), pipeline, job, store.ProfileObservation{Duration: 10 * time.Second, PeakCores: cores, PeakMemoryBytes: memory, CPUMeasured: true}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *sizingFixture) stats(t *testing.T, args ...string) (string, error) {
	t.Helper()
	inv, err := clisurface.Parse("sparkwing", append([]string{"runs", "stats", "--sizing"}, args...))
	if err != nil {
		t.Fatal(err)
	}
	manager, err := client.NewSizingManager(f.options)
	if err != nil {
		t.Fatal(err)
	}
	f.requests = nil
	var out bytes.Buffer
	err = observeSizing(t.Context(), inv, manager, &out)
	return out.String(), err
}

func sizingRows(t *testing.T, out string) []map[string]any {
	t.Helper()
	var rows []map[string]any
	for decoder := json.NewDecoder(strings.NewReader(out)); decoder.More(); {
		var row map[string]any
		if err := decoder.Decode(&row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestSizingReadsARealController(t *testing.T) {
	f := newSizingFixture(t, true)
	if out, err := f.stats(t, "-o", "json"); err != nil || out != "" {
		t.Fatalf("empty history: %q %v", out, err)
	}

	f.observe(t, "check", "", 1.5, 256<<20, 3)
	f.observe(t, "check", "compile", 1.5, 256<<20, 3)
	f.observe(t, "fanout", "idle", 0, 8<<20, 1)
	f.observe(t, "fanout", "work", 2, 64<<20, 1)

	out, err := f.stats(t, "--pipeline", "check", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	rows := sizingRows(t, out)
	if len(rows) != 1 || rows[0]["pipeline"] != "check" {
		t.Fatalf("--pipeline check returned %s", out)
	}
	charge, rollup := rows[0]["charge"].(map[string]any), rows[0]["rollup"].(map[string]any)
	if charge["source"] != "measured" || charge["cores"] != 1.5 || charge["memory_bytes"] != float64(256<<20) || rollup["sample_count"] != 3.0 || rollup["peak_cores"] != 1.5 {
		t.Fatalf("measurements lost: %s", out)
	}
	if out, err := f.stats(t, "--pipeline", "unknown", "-o", "json"); err != nil || out != "" {
		t.Fatalf("unknown pipeline: %q %v", out, err)
	}

	out, err = f.stats(t, "--pipeline", "fanout", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	row := sizingRows(t, out)[0]
	if rollup, present := row["rollup"]; !present || rollup != nil {
		t.Errorf("a pipeline with no run-level measurement reports %v, want null", rollup)
	}
	idle := row["jobs"].([]any)[0].(map[string]any)
	for _, field := range []string{"cpu_p50", "cpu_p95", "peak_cores"} {
		if value, present := idle[field]; !present || value != 0.0 {
			t.Errorf("a job measured at zero CPU reports %s %v (present %t), want 0", field, value, present)
		}
	}
	out, err = f.stats(t, "--pipeline", "fanout", "-o", "pretty")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fanout default - - ", "idle - 10.0s/10.0s 0.0/0.0/0.0 "} {
		if !strings.Contains(strings.Join(strings.Fields(out), " "), want) {
			t.Errorf("table omits %q:\n%s", want, out)
		}
	}
}

func TestSizingFollowsEveryPageOfARealController(t *testing.T) {
	f := newSizingFixture(t, true)
	const pipelines = 205
	for i := range pipelines {
		f.observe(t, fmt.Sprintf("pipeline-%03d", i), "", 1, 1<<20, 1)
	}
	out, err := f.stats(t, "-o", "plain")
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Fields(out)
	for i, name := range names {
		if name != fmt.Sprintf("pipeline-%03d", i) {
			t.Fatalf("row %d is %s", i, name)
		}
	}
	if len(names) != pipelines || len(f.requests) != 3 {
		t.Fatalf("read %d pipelines in %d requests, want %d in 3", len(names), len(f.requests), pipelines)
	}
}

func TestSizingSaysWhenAControllerKeepsNone(t *testing.T) {
	out, err := newSizingFixture(t, false).stats(t, "-o", "json")
	if err == nil || out != "" || !strings.Contains(err.Error(), "local controller") {
		t.Fatalf("remote controller: %q %v", out, err)
	}
}
