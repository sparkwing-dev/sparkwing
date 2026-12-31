package controller

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func sqliteFullError(t *testing.T) error {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "owner.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		"PRAGMA journal_mode=WAL",
		"CREATE TABLE sample (payload BLOB)",
		"PRAGMA max_page_count=2",
	} {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	_, full := db.ExecContext(t.Context(), "INSERT INTO sample VALUES (zeroblob(65536))")
	var sqliteErr *sqlite.Error
	if !errors.As(full, &sqliteErr) || sqliteErr.Code() != sqlite3.SQLITE_FULL {
		t.Fatalf("expected SQLite full error, got %v", full)
	}
	return full
}

func TestEveryLocalHostRouteAnswersDiskFullAsRetryable(t *testing.T) {
	full := sqliteFullError(t)
	f, _, tenant, _, _ := localHostAwardFixture(t)
	f.WithEngineController(&EngineController{ResolveTenant: selectorTenant(tenant.Team(), full)})
	principal := capability.Principal{Capability: capability.Capability{Team: string(tenant.Team()), Unit: capability.UnitNode}}
	for _, endpoint := range f.localHostEndpoints() {
		_, resolved := endpoint.ResolveTarget(t.Context(), principal, capability.Target{RunID: "run", NodeID: "job"})
		for phase, err := range map[string]error{"target lookup": resolved, "store call": engineLookupError(fmt.Errorf("apply: %w", full))} {
			response := httptest.NewRecorder()
			routepolicy.WritePolicyError(response, err)
			if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") == "" {
				t.Errorf("%s %s %s answered a full disk with %d, Retry-After %q", endpoint.Method, endpoint.Pattern, phase, response.Code, response.Header().Get("Retry-After"))
			}
		}
	}
}

func TestOwnerSnapshotRecoversFromDiskFull(t *testing.T) {
	full := sqliteFullError(t)
	for _, condition := range []string{"recovers", "owner_expires", "caller_cancels"} {
		t.Run(condition, func(t *testing.T) {
			f, _, tenant, _, bearer := localHostAwardFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			resolutions := 0
			f.WithTenantResolver(func(ctx context.Context, team store.Team) (TenantHandle, error) {
				if team != tenant.Team() {
					return nil, store.ErrNotFound
				}
				resolutions++
				if resolutions == 1 {
					if condition == "owner_expires" {
						if _, err := teststore.Exec(ctx, f.store, `UPDATE triggers SET lease_expires_at=1 WHERE team='a' AND id='run'`); err != nil {
							t.Fatal(err)
						}
					}
					return nil, full
				}
				if condition == "caller_cancels" {
					cancel()
					return nil, full
				}
				return tenant, nil
			})
			host, err := client.NewLocalHostClient(client.EngineOptions{
				URL:    "http://local",
				HTTP:   &http.Client{Transport: localHostRoundTripper{f.Handler()}},
				Bearer: func(context.Context) (string, error) { return bearer, nil },
			}, "run")
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			snapshot, err := host.ReadSnapshot(ctx, "run")
			switch condition {
			case "recovers":
				if err != nil || snapshot.Run.ID != "run" || resolutions != 2 {
					t.Fatalf("owner failed to recover: run=%q resolutions=%d err=%v", snapshot.Run.ID, resolutions, err)
				}
			case "owner_expires":
				var failure *apierr.Error
				if !errors.As(err, &failure) || failure.Code != hosterr.Unauthenticated || snapshot.Run.ID != "" || resolutions != 1 {
					t.Fatalf("expired owner was not fenced: run=%q resolutions=%d err=%v", snapshot.Run.ID, resolutions, err)
				}
			case "caller_cancels":
				if !errors.Is(err, context.Canceled) || snapshot.Run.ID != "" || resolutions != 2 {
					t.Fatalf("storage retry ignored caller cancellation: run=%q resolutions=%d err=%v", snapshot.Run.ID, resolutions, err)
				}
			}
		})
	}
}
