package store_test

import (
	"database/sql"
	"regexp"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

type schemaReference struct {
	child, parent string
	acts          bool
}

type schemaRoutine struct{ table, body string }

// A transaction keeps its verified authority across writes to authority-free tables, so no foreign-key action or
// trigger may carry such a write into a table authority verification reads.
func TestAuthorityFreeWritesReachNoAuthorityTable(t *testing.T) {
	for _, dialect := range []struct {
		name string
		open func(*testing.T) *store.Store
	}{{"sqlite", func(t *testing.T) *store.Store { return storetest.OpenSQLite(t) }}, {"postgres", storetest.OpenPostgres}} {
		t.Run(dialect.name, func(t *testing.T) {
			st := dialect.open(t)
			tables, references, routines := authoritySchema(t, st)
			inputs := store.AuthorityInputTablesForTest()
			for _, table := range append(store.AuthorityFreeTablesForTest(), inputs...) {
				if !slices.Contains(tables, table) {
					t.Errorf("schema has no table %s", table)
				}
			}
			reached := store.AuthorityFreeTablesForTest()
			for i := 0; i < len(reached); i++ {
				for _, ref := range references {
					if ref.acts && ref.parent == reached[i] && !slices.Contains(reached, ref.child) {
						reached = append(reached, ref.child)
					}
				}
			}
			for _, table := range reached {
				if slices.Contains(inputs, table) {
					t.Errorf("a foreign-key action carries an authority-free write into %s", table)
				}
			}
			for _, routine := range routines {
				if routine.table != "" && !slices.Contains(reached, routine.table) {
					continue
				}
				for _, input := range inputs {
					if regexp.MustCompile(`(?i)\b` + input + `\b`).MatchString(routine.body) {
						t.Errorf("trigger or function on %q names authority table %s:\n%s", routine.table, input, routine.body)
					}
				}
			}
		})
	}
}

// safety: an allowlisted name must be a base table, not a view; a rewrite rule counts as a routine on its table, and
// every function or procedure as a routine on no table, since any statement may call one.
func authoritySchema(t *testing.T, st *store.Store) (tables []string, references []schemaReference, routines []schemaRoutine) {
	t.Helper()
	ctx := t.Context()
	db := st.DB()
	query := func(q string, scan func(*sql.Rows) error) {
		t.Helper()
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				t.Fatal(err)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if st.Dialect() == store.DialectPostgres {
		query(`SELECT table_name FROM information_schema.tables WHERE table_schema=current_schema() AND table_type='BASE TABLE'`, func(r *sql.Rows) error {
			var name string
			err := r.Scan(&name)
			tables = append(tables, name)
			return err
		})
		query(`SELECT c.relname, p.relname, k.confdeltype NOT IN ('a','r') OR k.confupdtype NOT IN ('a','r') FROM pg_constraint k
 JOIN pg_class c ON c.oid=k.conrelid JOIN pg_class p ON p.oid=k.confrelid WHERE k.contype='f' AND k.connamespace=current_schema()::regnamespace`, func(r *sql.Rows) error {
			var ref schemaReference
			err := r.Scan(&ref.child, &ref.parent, &ref.acts)
			references = append(references, ref)
			return err
		})
		query(`SELECT c.relname, pg_get_triggerdef(g.oid) || ' ' || pg_get_functiondef(g.tgfoid) FROM pg_trigger g JOIN pg_class c ON c.oid=g.tgrelid
 WHERE NOT g.tgisinternal AND c.relnamespace=current_schema()::regnamespace`, func(r *sql.Rows) error {
			var routine schemaRoutine
			err := r.Scan(&routine.table, &routine.body)
			routines = append(routines, routine)
			return err
		})
		query(`SELECT c.relname, pg_get_ruledef(r.oid) FROM pg_rewrite r JOIN pg_class c ON c.oid=r.ev_class
 WHERE c.relnamespace=current_schema()::regnamespace AND r.rulename<>'_RETURN'`, func(r *sql.Rows) error {
			var routine schemaRoutine
			err := r.Scan(&routine.table, &routine.body)
			routines = append(routines, routine)
			return err
		})
		query(`SELECT pg_get_functiondef(oid) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace AND prokind IN ('f','p')`, func(r *sql.Rows) error {
			var routine schemaRoutine
			err := r.Scan(&routine.body)
			routines = append(routines, routine)
			return err
		})
		return tables, references, routines
	}
	query(`SELECT name FROM sqlite_master WHERE type='table'`, func(r *sql.Rows) error {
		var name string
		err := r.Scan(&name)
		tables = append(tables, name)
		return err
	})
	for _, table := range tables {
		query(`SELECT "table",on_update,on_delete FROM pragma_foreign_key_list('`+table+`')`, func(r *sql.Rows) error {
			ref := schemaReference{child: table}
			var onUpdate, onDelete string
			err := r.Scan(&ref.parent, &onUpdate, &onDelete)
			passive := func(action string) bool { return action == "NO ACTION" || action == "RESTRICT" }
			ref.acts = !passive(onUpdate) || !passive(onDelete)
			references = append(references, ref)
			return err
		})
	}
	query(`SELECT tbl_name,sql FROM sqlite_master WHERE type='trigger'`, func(r *sql.Rows) error {
		var routine schemaRoutine
		err := r.Scan(&routine.table, &routine.body)
		routines = append(routines, routine)
		return err
	})
	return tables, references, routines
}
