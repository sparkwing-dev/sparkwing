package store_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func schema58Store(t *testing.T, target *storetest.Target) {
	t.Helper()
	st := target.Open(t)
	store.RewindToSchema58ForTest(t, st)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFailedUpgradeLeavesTheEarlierStoreUnchanged(t *testing.T) {
	target := storetest.New(t)
	schema58Store(t, target)
	location, dialect := target.Path(), store.DialectSQLite
	if location == "" {
		location, dialect = target.DSN(), store.DialectPostgres
	}
	// safety: the planted name fails a later statement after the columns are added.
	mutate(t, dialect, location, `CREATE INDEX idx_runs_active_concurrency ON runs(team)`)
	if st, err := target.TryOpen(); err == nil {
		_ = st.Close()
		t.Fatal("upgrade succeeded over a conflicting index")
	} else if !strings.Contains(err.Error(), "upgrade store schema 58 to 59") || !strings.Contains(err.Error(), "the store is unchanged") {
		t.Fatalf("refusal %q does not name the failed step", err)
	}
	mutate(t, dialect, location, `DROP INDEX idx_runs_active_concurrency`)
	if dialect == store.DialectSQLite {
		// hack: the failed attempt's backup name carries the one-second timestamp the retry would use.
		backups, err := filepath.Glob(location + ".schema-58-*.bak")
		if err != nil || len(backups) != 1 {
			t.Fatalf("failed upgrade backups %q: %v", backups, err)
		}
		if err := os.Remove(backups[0]); err != nil {
			t.Fatal(err)
		}
	}
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("retried upgrade differs: %s", shapeDiff(a, b))
	}
	if a, b := schemaStamp(t, upgraded), schemaStamp(t, fresh); a != b {
		t.Fatalf("retried upgrade stamp %q, fresh %q", a, b)
	}
}

// safety: tableIndexes lists each of table's indexes with its definition, which schemaShape leaves out.
func tableIndexes(t *testing.T, st *store.Store, table string) string {
	t.Helper()
	query := `SELECT name || ' ' || sql FROM sqlite_master WHERE type='index' AND tbl_name=? AND sql IS NOT NULL ORDER BY name`
	if st.Dialect() == store.DialectPostgres {
		query = `SELECT indexname || ' ' || replace(indexdef, current_schema() || '.', '') FROM pg_indexes WHERE schemaname=current_schema() AND tablename=$1 ORDER BY 1`
	}
	rows, err := st.DB().Query(query, table)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

func schemaStamp(t *testing.T, st *store.Store) string {
	t.Helper()
	var version int
	var digest string
	if err := st.DB().QueryRow(`SELECT version, baseline_digest FROM sparkwing_schema_version`).Scan(&version, &digest); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d %s", version, digest)
}

func TestSchemaUpgradeRefusesEveryOtherStore(t *testing.T) {
	for name, tc := range map[string]struct {
		statement string
		want      []string
	}{
		"unknown digest":    {`UPDATE sparkwing_schema_version SET baseline_digest='other'`, []string{`"other" is not the v0.92.0 baseline`, "left the store unchanged", "open it once with Sparkwing v0.92.0"}},
		"missing digest":    {`UPDATE sparkwing_schema_version SET baseline_digest=''`, []string{`"" is not the v0.92.0 baseline`, "left the store unchanged"}},
		"older than 58":     {`UPDATE sparkwing_schema_version SET version=57`, []string{"version 57 is older", "open it once with Sparkwing v0.99.0", "this build cannot upgrade it", "back up the store"}},
		"newer than binary": {fmt.Sprintf(`UPDATE sparkwing_schema_version SET version=%d`, store.ExpectedSchemaVersion()+1), []string{fmt.Sprintf("version %d is newer", store.ExpectedSchemaVersion()+1), "upgrade the installed CLI (`sparkwing update`)"}},
	} {
		t.Run(name, func(t *testing.T) {
			target := storetest.New(t)
			schema58Store(t, target)
			location := target.Path()
			dialect := store.DialectSQLite
			if location == "" {
				location, dialect = target.DSN(), store.DialectPostgres
			}
			mutate(t, dialect, location, tc.statement)
			st, err := target.TryOpen()
			if err == nil {
				_ = st.Close()
				t.Fatal("opened a store this binary must refuse")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q omits %q", err, want)
				}
			}
			if store.ExecRawForTest(t.Context(), dialect, location, `SELECT concurrency_ref FROM runs`) == nil {
				t.Fatal("a refused store was upgraded")
			}
		})
	}
}

func TestOpenRefusesAStoreWhoseOIDCAuditScrubIsPending(t *testing.T) {
	const pending = `UPDATE audit_privacy_migrations SET completed=0`
	const minted = `INSERT INTO audit_events(id,ts,kind,attrs,run_id,actor) VALUES ('minted',1,'oidc.minted','{"audience":"person@example.test"}','run','controller')`
	for name, tc := range map[string]struct {
		version    int
		statements []string
		refused    bool
	}{
		"schema 59, pending with OIDC history":    {59, []string{pending, minted}, true},
		"schema 58, pending with OIDC history":    {58, []string{pending, minted}, true},
		"schema 59, pending without OIDC history": {59, []string{pending}, false},
		"schema 58, pending without OIDC history": {58, []string{pending}, false},
		"schema 59, scrubbed":                     {59, []string{minted}, false},
	} {
		t.Run(name, func(t *testing.T) {
			bothDialects(t, func(t *testing.T, target *storetest.Target) {
				st := target.Open(t)
				if tc.version == 58 {
					store.RewindToSchema58ForTest(t, st)
				}
				for _, statement := range tc.statements {
					if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
						t.Fatal(err)
					}
				}
				before := schemaStamp(t, st)
				opened, err := target.TryOpen()
				if err == nil {
					err = opened.Close()
				}
				if !tc.refused {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "start the Sparkwing v0.99.0 controller on it once with the usual secrets key") {
					t.Fatalf("open = %v, want a refusal that names v0.99.0 and the secrets key", err)
				}
				if after := schemaStamp(t, st); after != before {
					t.Fatalf("refused store changed from %q to %q", before, after)
				}
			})
		})
	}
}

func TestPostgresSchemaUpgradeRunsOnceUnderConcurrentOpens(t *testing.T) {
	target := storetest.NewPostgres(t)
	schema58Store(t, target)
	const openers = 8
	errs := make([]error, openers)
	var wg sync.WaitGroup
	for i := range openers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, err := target.TryOpen()
			if err == nil {
				err = st.Close()
			}
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("opener %d: %v", i, err)
		}
	}
	var rows, version int
	if err := target.Open(t).DB().QueryRow(`SELECT COUNT(*), MAX(version) FROM sparkwing_schema_version`).Scan(&rows, &version); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || version != store.ExpectedSchemaVersion() {
		t.Fatalf("schema version rows %d at %d, want one at %d", rows, version, store.ExpectedSchemaVersion())
	}
}

func mutate(t *testing.T, dialect store.Dialect, location, statement string) {
	t.Helper()
	if err := store.ExecRawForTest(t.Context(), dialect, location, statement); err != nil {
		t.Fatal(err)
	}
}

// safety: column order counts, because a migration that adds a column mid-table
// leaves upgraded stores unlike fresh ones.
func schemaShape(t *testing.T, st *store.Store) string {
	t.Helper()
	queries := []string{
		`SELECT m.name || ' ' || f.id || ' ' || f.seq || ' ' || f."table" || ' ' || f."from" || ' ' || f."to" || ' ' || f.on_update || ' ' || f.on_delete FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f WHERE m.type='table' ORDER BY m.name,f.id,f.seq`,
		`SELECT m.name || '.' || p.cid || '.' || p.name || '.' || p.type || '.' || p."notnull" || '.' || COALESCE(p.dflt_value, '') FROM sqlite_master m JOIN pragma_table_xinfo(m.name) p WHERE m.type = 'table' ORDER BY m.name, p.cid`,
		`SELECT m.name || '.' || p."table" || '.' || p."from" || '.' || p."to" || '.' || p.on_delete FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) p WHERE m.type='table' ORDER BY 1`,
		`SELECT type || ' ' || name || ' ' || tbl_name FROM sqlite_master WHERE type <> 'table' AND name NOT LIKE 'sqlite_%' ORDER BY type, name`,
		`SELECT name || ' ' || sql FROM sqlite_master WHERE type IN ('view','trigger') ORDER BY name`,
	}
	if st.Dialect() == store.DialectPostgres {
		// safety: fixture downgrades leave dropped-column ordinal gaps in Postgres; compare visible column order.
		queries = []string{
			`SELECT table_name || '.' || row_number() OVER (PARTITION BY table_name ORDER BY ordinal_position) || '.' || column_name || '.' || data_type || '.' || is_nullable || '.' || COALESCE(column_default, '') || '.' || COALESCE(generation_expression, '') FROM information_schema.columns WHERE table_schema = current_schema() ORDER BY table_name, ordinal_position`,
			`SELECT conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = current_schema()::regnamespace ORDER BY 1`,
			`SELECT indexname || ' ' || tablename FROM pg_indexes WHERE schemaname = current_schema() ORDER BY 1`,
			`SELECT table_name || ' ' || view_definition FROM information_schema.views WHERE table_schema = current_schema() ORDER BY 1`,
			`SELECT event_object_table || ' ' || trigger_name || ' ' || event_manipulation FROM information_schema.triggers WHERE trigger_schema = current_schema() ORDER BY 1`,
		}
	}
	var out []string
	for _, q := range queries {
		rows, err := st.DB().Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out = append(out, line)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return strings.Join(out, "\n")
}

func shapeDiff(a, b string) string {
	left, right := strings.Split(a, "\n"), strings.Split(b, "\n")
	seen := map[string]int{}
	for _, l := range right {
		seen[l]++
	}
	var out []string
	for _, l := range left {
		if seen[l] > 0 {
			seen[l]--
			continue
		}
		out = append(out, "upgraded only: "+l)
	}
	for l, n := range seen {
		for range n {
			out = append(out, "fresh only: "+l)
		}
	}
	return strings.Join(out, "\n")
}

func TestSchema58UpgradesRunConcurrency(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		schema58Store(t, target)
		upgraded := target.Open(t)
		if _, err := upgraded.DB().ExecContext(t.Context(), "SELECT concurrency_repository, concurrency_ref FROM runs LIMIT 0"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(tableIndexes(t, upgraded, "runs"), "idx_runs_active_concurrency") {
			t.Fatal("missing active concurrency index after upgrade")
		}
	})
}
