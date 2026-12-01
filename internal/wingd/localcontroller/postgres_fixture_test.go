//go:build unix

package localcontroller

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/credentials"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

// safety: under SPARKWING_TEST_STORE=postgres the services bind to a fresh PostgreSQL database exactly as
// Config.Open binds SQLite, so the award tests cover both dialects without a product hook.
func openAwardFixture(t *testing.T, bind func(context.Context, Binding) (Services, error)) (*localController, *sql.DB) {
	t.Helper()
	if os.Getenv("SPARKWING_TEST_STORE") != "postgres" {
		return openFixture(t, bind), nil
	}
	ctx := t.Context()
	home := t.TempDir()
	epoch, err := credentials.LoadOrCreateEpoch(home)
	if err != nil {
		t.Fatal(err)
	}
	var services Services
	var binding Binding
	dsn := postgresAwardDatabase(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := store.OpenPostgres(ctx, dsn, store.WithCredentialEpoch(epoch), store.WithPolicies(func(s *store.Store) (store.Policies, error) {
		tenant, err := s.ForTeam(ctx, store.DefaultTeam)
		if err != nil {
			return store.Policies{}, err
		}
		binding = Binding{Home: home, Store: s, Tenant: tenant, Controller: controller.NewEngineController(s, controller.EngineController{})}
		services, err = bind(ctx, binding)
		return services.Policies, err
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureCredentialEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	c := &localController{State: services.State, services: services, store: s, operator: s.AsOperator(), tenant: binding.Tenant}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c, db
}

func postgresAwardDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("SPARKWING_TEST_PG_URL")
	if strings.TrimSpace(base) == "" {
		t.Fatal("SPARKWING_TEST_STORE=postgres requires SPARKWING_TEST_PG_URL")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := "sw_local_award_" + strings.ToLower(rand.Text()[:12])
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	target.Path = "/" + name
	return target.String()
}
