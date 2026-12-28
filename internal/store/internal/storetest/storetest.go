// Package storetest opens stores for the internal/store suite in whichever
// dialect the run selects, so one test body covers both.
package storetest

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
)

const (
	// dialectEnv selects the dialect the suite runs against; "postgres"
	// is the only value that changes anything.
	dialectEnv = "SPARKWING_TEST_STORE"
	// URLEnv names the Postgres server that test stores
	// are created on.
	URLEnv = "SPARKWING_TEST_PG_URL"
)

func suiteRunsOnPostgres() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(dialectEnv)), "postgres")
}

// Target is a store location that survives Close, so a test can open it
// again the way a migration test reopens a database.
type Target struct {
	t       testing.TB
	dialect store.Dialect
	path    string
	dsn     string
}

// New reserves a location in the suite's dialect: a file under the test's
// temporary directory, or a schema of its own on the configured server.
func New(t *testing.T) *Target {
	t.Helper()
	if !suiteRunsOnPostgres() {
		return &Target{t: t, dialect: store.DialectSQLite, path: filepath.Join(t.TempDir(), "state.db")}
	}
	dsn := os.Getenv(URLEnv)
	if strings.TrimSpace(dsn) == "" {
		t.Fatalf("%s=postgres requires %s to name a reachable Postgres", dialectEnv, URLEnv)
	}
	return &Target{t: t, dialect: store.DialectPostgres, dsn: newSchema(t, dsn)}
}

// NewSQLite reserves a SQLite file whatever the suite's dialect is, for
// the few tests that name both dialects themselves.
func NewSQLite(t *testing.T) *Target {
	t.Helper()
	return &Target{t: t, dialect: store.DialectSQLite, path: filepath.Join(t.TempDir(), "state.db")}
}

// OpenSQLite opens a SQLite store whatever the suite's dialect is.
func OpenSQLite(t *testing.T, opts ...store.Option) *store.Store {
	t.Helper()
	return NewSQLite(t).Open(t, opts...)
}

// NewPostgres reserves a Postgres schema whatever the suite's dialect is.
// Without a configured server the test skips, or fails when
// SPARKWING_REQUIRE_PG is set.
func NewPostgres(t *testing.T) *Target {
	t.Helper()
	return &Target{t: t, dialect: store.DialectPostgres, dsn: newSchema(t, PostgresURL(t))}
}

// PostgresURL returns the configured server URL. Without one, a suite that
// selected the Postgres dialect fails, and any other suite skips unless
// SPARKWING_REQUIRE_PG is set.
func PostgresURL(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv(URLEnv)
	if strings.TrimSpace(dsn) == "" {
		if suiteRunsOnPostgres() {
			t.Fatalf("%s=postgres requires %s to name a reachable Postgres", dialectEnv, URLEnv)
		}
		testenv.NoPostgres(t, URLEnv+" not set; skipping Postgres test")
	}
	return dsn
}

// Open opens a store for the test in the suite's dialect.
func Open(t *testing.T, opts ...store.Option) *store.Store {
	t.Helper()
	if suiteRunsOnPostgres() {
		return newClonedPostgres(t, PostgresURL(t)).Open(t, opts...)
	}
	st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"), append(defaultOptions(), opts...)...)
	if err == nil {
		err = configure(st)
	}
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close sqlite store: %v", err)
		}
	})
	return st
}

// OpenPostgres opens a fresh Postgres fixture whatever the suite's
// dialect is, skipping when no server is configured.
func OpenPostgres(t *testing.T) *store.Store {
	t.Helper()
	return OpenPostgresFor(t)
}

// OpenPostgresFor is OpenPostgres for a benchmark or any other test.
func OpenPostgresFor(t testing.TB) *store.Store {
	t.Helper()
	return newClonedPostgres(t, PostgresURL(t)).Open(t)
}

// DSN is the schema-scoped connection string the target opens, empty
// under SQLite.
func (tg *Target) DSN() string { return tg.dsn }

// Path is the SQLite file the target opens, empty under Postgres.
func (tg *Target) Path() string { return tg.path }

// Open opens the target and closes the store when the test ends.
func (tg *Target) Open(t testing.TB, opts ...store.Option) *store.Store {
	t.Helper()
	st, err := tg.open(opts...)
	if err != nil {
		t.Fatalf("open %s store: %v", tg.dialect, err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close %s store: %v", tg.dialect, err)
		}
	})
	return st
}

// TryOpen opens the target and hands back the failure instead of ending
// the test, for the tests whose subject is a refused open.
func (tg *Target) TryOpen(opts ...store.Option) (*store.Store, error) {
	return tg.open(opts...)
}

func (tg *Target) open(opts ...store.Option) (*store.Store, error) {
	if tg.dialect == store.DialectPostgres {
		st, err := teststore.OpenPostgres(tg.t, context.Background(), tg.dsn, append(defaultOptions(), opts...)...)
		if err == nil {
			err = configure(st)
		}
		return st, err
	}
	st, err := teststore.OpenExisting(tg.t, tg.path, append(defaultOptions(), opts...)...)
	if err == nil {
		err = configure(st)
	}
	return st, err
}

func newSchema(t testing.TB, baseDSN string) string {
	t.Helper()
	schema := schemaName(t.Name())

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	admin, err := sql.Open("pgx", baseDSN)
	if err != nil {
		t.Fatalf("open admin postgres: %v", err)
	}
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS `+schema); err != nil {
		if closeErr := admin.Close(); closeErr != nil {
			t.Logf("close admin postgres: %v", closeErr)
		}
		t.Fatalf("create schema %s: %v", schema, err)
	}
	if err := admin.Close(); err != nil {
		t.Fatalf("close admin postgres: %v", err)
	}

	t.Cleanup(func() {
		// safety: t.Context is cancelled before Cleanup runs, so the drop
		// needs a context of its own.
		cleanup, err := sql.Open("pgx", baseDSN)
		if err != nil {
			t.Errorf("open postgres to drop schema %s: %v", schema, err)
			return
		}
		if _, err := cleanup.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
		if err := cleanup.Close(); err != nil {
			t.Errorf("close postgres after dropping schema %s: %v", schema, err)
		}
	})
	return withSearchPath(baseDSN, schema)
}

// Rebind translates a query written with SQLite's "?" placeholders into
// the dialect the store speaks, so one raw statement seeds both.
func Rebind(st *store.Store, query string) string {
	if st.Dialect() != store.DialectPostgres {
		return query
	}
	var out strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			fmt.Fprintf(&out, "$%d", n)
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func withSearchPath(dsn, schema string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%ssearch_path=%s", dsn, sep, schema)
}

// Unique returns a short token that is distinct within one test binary,
// for naming schemas and other shared resources.
func Unique() string {
	uniqCounter.Lock()
	defer uniqCounter.Unlock()
	uniqCounter.n++
	return fmt.Sprintf("%d_%d", time.Now().UnixNano()&0xffffff, uniqCounter.n)
}

var uniqCounter struct {
	sync.Mutex
	n int
}

// safety: Postgres truncates an over-long identifier at the tail, which
// is where the uniquifier sits, so the whole name stays under 63 bytes.
func schemaName(testName string) string {
	const prefix = "sw_test_"
	const identifierLimit = 63
	unique := Unique()
	name := sanitize(testName)
	if room := identifierLimit - len(prefix) - len(unique) - 1; len(name) > room {
		name = name[:max(room, 0)]
	}
	return prefix + name + "_" + unique
}

func sanitize(s string) string {
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return '_'
	}, s)
	return out
}

func configure(st *store.Store) error {
	_, err := teststore.Exec(context.Background(), st, `INSERT INTO settings(key,value) VALUES ('payment_mode',?) ON CONFLICT(key) DO NOTHING`, []byte(`"test"`))
	return err
}

func defaultOptions() []store.Option {
	cipher, err := secrets.NewCipher(make([]byte, secrets.KeySize))
	if err != nil {
		panic(err)
	}
	return []store.Option{store.WithPolicies(func(*store.Store) (store.Policies, error) {
		return store.Policies{Intake: IntakePolicy{}, SessionKeys: cipher, RunEnvironment: cipher}, nil
	})}
}

// IntakePolicy supplies external intake facts while keeping the store's canonical sealing.
type IntakePolicy struct{}

func (IntakePolicy) ResolveIntake(ctx context.Context, reader capability.AuthorityResolver, request store.IntakeRequest) (store.IntakePolicyFacts, error) {
	_, err := reader.ResolveAuthority(ctx, request.Authority)
	return store.IntakePolicyFacts{Options: &request.Request.Options, LogRetentionClass: "r30", LogRetentionDays: 30}, err
}
