package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/localcontroller"
)

func TestLocalControllerOwnerCanWriteStorageSettings(t *testing.T) {
	options := productionLocalPolicyClient(t)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, options.URL+"/api/v1/operator/object-store/settings", strings.NewReader(`{"run_retention_days":7}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := options.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("storage settings write returned %d: %s", response.StatusCode, body)
	}
}

func TestLocalRetentionCLIChangesPolicyBeforeNextWorkerPass(t *testing.T) {
	now := time.Now()
	var st *store.Store
	var retire func(context.Context) bool
	options := productionLocalPolicyClientWithBinding(t, t.TempDir(), func(b localcontroller.Binding, services localcontroller.Services) {
		st, retire = b.Store, services.Retire
		teststore.RegisterSQLite(t, b.Store, filepath.Join(b.Home, "state.db"))
	}, teststore.WithClock(func() time.Time { return now }))
	manager, err := client.NewOperatorManager(options)
	if err != nil {
		t.Fatal(err)
	}
	connect := func(context.Context, string) (controllerwire.OperatorManager, func(), error) {
		return manager, func() {}, nil
	}
	run := func(command string, flags ...string) (controllerwire.StorageSettings, error) {
		t.Helper()
		args := append([]string{"operator", "object-store", command, "-o", "json"}, flags...)
		inv, err := clisurface.Parse("sparkwing", args)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runOperatorObjectStoreCommand(t.Context(), inv, &out, connect); err != nil {
			return controllerwire.StorageSettings{}, err
		}
		var settings controllerwire.StorageSettings
		if err := json.Unmarshal(out.Bytes(), &settings); err != nil {
			t.Fatal(err)
		}
		return settings, nil
	}
	for _, output := range []struct{ format, want string }{
		{"plain", "run_retention_days\t0\n"},
		{"pretty", "Default tier: none\n"},
	} {
		inv, err := clisurface.Parse("sparkwing", []string{"operator", "object-store", "show-settings", "-o", output.format})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runOperatorObjectStoreCommand(t.Context(), inv, &out, connect); err != nil || !strings.Contains(out.String(), output.want) {
			t.Fatalf("show-settings %s = %q, %v, want %q", output.format, out.String(), err, output.want)
		}
	}
	if err := st.AsOperator().WriteStorageSettings(t.Context(), teststore.OperatorAuthorized(t, st, ""), store.StorageSettings{AuditRetentionDays: 30, NodeMetricRetentionDays: 14, DatabaseAlarmBytes: 1024, DefaultTier: "free"}); err != nil {
		t.Fatal(err)
	}
	for i, seed := range []struct{ id, status string }{
		{"expired", "success"}, {"pinned", "success"}, {"newest-success", "success"}, {"latest", "failed"},
	} {
		created := now.AddDate(0, 0, -45+i)
		if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, store.Run{RunSummary: runstate.RunSummary{
			ID: seed.id, Number: int64(i + 1), Pipeline: "retention", Status: seed.status, CreatedAt: created,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	db := teststore.SQL(t, st)
	if _, err := db.Exec(`INSERT INTO run_pins(team,run_id,pinned_by,pinned_at) VALUES (?,?,?,?)`,
		store.DefaultTeam, "pinned", "fixture", now.UnixNano()); err != nil {
		t.Fatal(err)
	}
	remaining := func() string {
		t.Helper()
		var ids string
		if err := db.QueryRow(`SELECT group_concat(id, ',') FROM (SELECT id FROM runs ORDER BY id)`).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	retire(t.Context())
	if ids := remaining(); ids != "expired,latest,newest-success,pinned" {
		t.Fatalf("runs before setting retention = %s", ids)
	}
	want := controllerwire.StorageSettings{AuditRetentionDays: 30, RunRetentionDays: 7, NodeMetricRetentionDays: 14, DatabaseAlarmBytes: 1024, DefaultTier: "free"}
	if got, err := run("set-retention", "--run-retention-days", "7"); got != want || err != nil {
		t.Fatalf("set settings = %+v, %v, want %+v", got, err, want)
	}
	if got, err := run("show-settings"); got != want || err != nil {
		t.Fatalf("read settings = %+v, %v, want %+v", got, err, want)
	}
	want.NodeMetricRetentionDays = 21
	if got, err := run("set-retention", "--node-metric-retention-days", "21"); got != want || err != nil {
		t.Fatalf("set metric retention = %+v, %v, want %+v", got, err, want)
	}
	if !retire(t.Context()) {
		t.Fatal("the next worker pass found no run to retire")
	}
	var marked string
	if err := db.QueryRow(`SELECT run_id FROM run_retirements`).Scan(&marked); err != nil || marked != "expired" {
		t.Fatalf("marked run = %q, %v", marked, err)
	}
	for pass := 0; pass < 5 && retire(t.Context()); pass++ {
	}
	if ids := remaining(); ids != "latest,newest-success,pinned" {
		t.Fatalf("runs after next retirement pass = %s", ids)
	}
}

func TestRetentionCLIRejectsInvalidFlagsBeforeConnecting(t *testing.T) {
	for _, flags := range [][]string{nil, {"--run-retention-days=abc"}, {"--run-retention-days=-1"}, {"--node-metric-retention-days=106752"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			inv, err := clisurface.Parse("sparkwing", append([]string{"operator", "object-store", "set-retention"}, flags...))
			if err != nil {
				t.Fatal(err)
			}
			err = runOperatorObjectStoreCommand(t.Context(), inv, io.Discard, func(context.Context, string) (controllerwire.OperatorManager, func(), error) {
				t.Fatal("invalid flags reached the controller connector")
				return nil, nil, nil
			})
			if code := exitCodeFor(err); code != int(clisurface.ExitUsage) {
				t.Fatalf("exit code = %d, want usage error: %v", code, err)
			}
		})
	}
}
