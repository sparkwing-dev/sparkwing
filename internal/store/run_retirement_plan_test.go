package store

import (
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// safety: boundedChildTables hold only live or per-pipeline rows, so a team-wide probe of them stays small: holders,
// waiters and claim contexts exist while their work does, pins one per pipeline, uploads are read only while
// unexpired, and retirement marks are the drain's own backlog, read in due order up to the first not yet due.
var boundedChildTables = []string{"pipeline_success_pins", "concurrency_holders", "concurrency_waiters", "claim_contexts", "uploads", "run_retirements"}

// safety: planSchemaDB is the schema without SQLite's queue-count triggers. Retirement never deletes a live run, and
// queue_node_delete, which fires for any deleted job that is not done, as a finished run can still have, costs one
// primary-key lookup on runs and one update of the counter row when it fires, never a scan; the programs EXPLAIN
// shows for them would only report probes the guard is not about.
func planSchemaDB(t *testing.T) *sql.DB {
	t.Helper()
	db := rewriteSchemaDB(t)
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='trigger' AND name LIKE 'queue_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var triggers []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	for _, name := range triggers {
		rewriteSchemaExec(t, db, `DROP TRIGGER `+name)
	}
	return db
}

func TestRetirementDeletesSeekByRunInsteadOfWalkingTeamHistory(t *testing.T) {
	db := planSchemaDB(t)
	objects, leading := sqliteObjects(t, db)
	for _, statement := range []string{
		`DELETE FROM runs WHERE team = 'a' AND id = 'r'`,
		`DELETE FROM nodes WHERE team = 'a' AND run_id = 'r' AND node_id IN ('n')`,
		`DELETE FROM events WHERE team = 'a' AND run_id = 'r' AND seq IN (SELECT seq FROM events WHERE team = 'a' AND run_id = 'r' ORDER BY seq LIMIT 10)`,
		`DELETE FROM claim_requirements WHERE team = 'a' AND id = 'q'
AND NOT EXISTS (SELECT 1 FROM nodes WHERE team = 'a' AND claim_requirements_ref = 'q')
AND NOT EXISTS (SELECT 1 FROM triggers WHERE team = 'a' AND claim_requirements_ref = 'q')
AND NOT EXISTS (SELECT 1 FROM claim_contexts WHERE team = 'a' AND requirements = 'q')`,
	} {
		for _, probe := range sqliteProbes(t, db, statement, objects, leading) {
			if !slices.Contains(boundedChildTables, probe.table) {
				t.Errorf("%s\n%s %s by team alone", statement, probe.kind, probe.object)
			}
		}
	}
}

func TestRetirementMarkingAndDrainingSeekWithoutSorting(t *testing.T) {
	db := planSchemaDB(t)
	objects, leading := sqliteObjects(t, db)
	statements := []string{retentionCandidateSQL, keepReasonsSQL, workInFlightSQL, pendingRetirementsSQL, retiringLogSlotsSQL}
	for _, edge := range runDependentEdges {
		statements = append(statements, dependentRunsSQL(edge, 3))
	}
	for _, statement := range statements {
		for _, probe := range sqliteProbes(t, db, statement, objects, leading) {
			if !slices.Contains(boundedChildTables, probe.table) {
				t.Errorf("%s\n%s %s by team alone", statement, probe.kind, probe.object)
			}
		}
		if sorts := sqliteSorts(t, db, statement); sorts > 0 {
			t.Errorf("%s\nsorts its rows instead of reading them in index order", statement)
		}
	}
}

// safety: sqliteSorts counts the sorters a statement's program opens; reading rows in index order opens none.
func sqliteSorts(t *testing.T, db *sql.DB, statement string) int {
	t.Helper()
	rows, err := db.Query(`EXPLAIN `+statement, make([]any, strings.Count(statement, "?"))...)
	if err != nil {
		t.Fatal(err)
	}
	sorts := 0
	for rows.Next() {
		var addr, p1, p2, p3, p5 int64
		var opcode string
		var p4, comment sql.NullString
		if err := rows.Scan(&addr, &opcode, &p1, &p2, &p3, &p4, &p5, &comment); err != nil {
			t.Fatal(err)
		}
		if opcode == "SorterOpen" {
			sorts++
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return sorts
}

type sqliteProbe struct{ kind, object, table string }

// safety: sqliteObjects maps each b-tree root page to its table or index and each index to its first column.
func sqliteObjects(t *testing.T, db *sql.DB) (map[int64][2]string, map[string]string) {
	t.Helper()
	rows, err := db.Query(`SELECT name,tbl_name,rootpage FROM sqlite_master WHERE rootpage > 0`)
	if err != nil {
		t.Fatal(err)
	}
	objects := map[int64][2]string{}
	for rows.Next() {
		var name, table string
		var root int64
		if err := rows.Scan(&name, &table, &root); err != nil {
			t.Fatal(err)
		}
		objects[root] = [2]string{name, table}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	leading := map[string]string{}
	for _, object := range objects {
		var column sql.NullString
		err := db.QueryRow(`SELECT name FROM pragma_index_info(?) WHERE seqno = 0`, object[0]).Scan(&column)
		if err == nil {
			leading[object[0]] = column.String
		} else if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
	}
	return objects, leading
}

// safety: sqliteProbes lists every full scan, and every index seek keyed by team alone, in a statement's program,
// including the foreign-key cascades SQLite compiles into it.
func sqliteProbes(t *testing.T, db *sql.DB, statement string, objects map[int64][2]string, leading map[string]string) []sqliteProbe {
	t.Helper()
	rows, err := db.Query(`EXPLAIN `+statement, make([]any, strings.Count(statement, "?"))...)
	if err != nil {
		t.Fatal(err)
	}
	cursors := map[int64][2]string{}
	var probes []sqliteProbe
	for rows.Next() {
		var addr, p1, p2, p3, p5 int64
		var opcode string
		var p4, comment sql.NullString
		if err := rows.Scan(&addr, &opcode, &p1, &p2, &p3, &p4, &p5, &comment); err != nil {
			t.Fatal(err)
		}
		switch opcode {
		case "OpenRead", "OpenWrite":
			cursors[p1] = objects[p2]
		case "Rewind", "Last":
			if object, ok := cursors[p1]; ok {
				probes = append(probes, sqliteProbe{"scans", object[0], object[1]})
			}
		case "SeekGE", "SeekGT", "SeekLE", "SeekLT":
			object, ok := cursors[p1]
			keys, err := strconv.Atoi(p4.String)
			if ok && err == nil && keys == 1 && leading[object[0]] == "team" {
				probes = append(probes, sqliteProbe{"seeks", object[0], object[1]})
			}
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return probes
}
