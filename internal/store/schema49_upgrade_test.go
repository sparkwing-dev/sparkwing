package store

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestSchema49UpgradesShippedSchema48AndStartsCountingExistingJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema48.db")
	db, err := rawDBForTest(DialectSQLite, path)
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, db, Schema48DDLForTest(t, DialectSQLite))
	rewriteSchemaExec(t, db, `INSERT INTO teams(name,created_at,updated_at) VALUES ('default',1,1)`)
	rewriteSchemaExec(t, db, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
VALUES ('default','live',1,'ci','pending',X'7B7D','hash',1,'gh:1','host','execute','account',1,NULL,'r30',30),
       ('default','past',2,'ci','success',X'7B7D','hash',1,'gh:1','host','execute','account',1,2,'r30',30)`)
	rewriteSchemaExec(t, db, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,claimed_by,capability_prefix,lease_expires_at,generation,started_at,attempt,spec_json,execution_json)
VALUES
 ('default','live','waiting','pending',NULL,NULL,'',NULL,0,NULL,0,X'7B7D',X'7B7D'),
 ('default','live','ready','pending',1,NULL,'',NULL,0,NULL,0,X'7B7D',X'7B7D'),
 ('default','live','claimed','pending',1,'runner','claim',9,1,NULL,0,X'7B7D',X'7B7D'),
 ('default','live','running','running',1,'runner','claim',9,1,2,1,X'7B7D',X'7B7D'),
 ('default','live','approval','approval_pending',NULL,NULL,'',NULL,0,NULL,0,X'7B7D',X'7B7D'),
 ('default','past','inactive','pending',1,NULL,'',NULL,0,NULL,0,X'7B7D',X'7B7D')`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	fresh := newTestStore(t)
	objects := func(s *Store) map[string]string {
		t.Helper()
		rows, err := s.db.Query(`SELECT name,sql FROM sqlite_master WHERE (type='index' OR type='trigger') AND
 (name LIKE 'idx_%_due_%' OR name LIKE 'idx_%_reap_%' OR name='idx_nodes_claim_attention' OR name LIKE 'queue_%')`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		found := map[string]string{}
		for rows.Next() {
			var name, ddl string
			if err := rows.Scan(&name, &ddl); err != nil {
				t.Fatal(err)
			}
			found[name] = ddl
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if got, want := objects(s), objects(fresh); !reflect.DeepEqual(got, want) {
		t.Fatalf("upgraded indexes or triggers differ from fresh schema: got %v, want %v", got, want)
	}
	want := map[string]int{"waiting": 1, "ready": 1, "claimed": 1, "running": 1, "approval_pending": 1}
	check := func() {
		t.Helper()
		got, err := s.AsOperator().CountNodesByQueueState(t.Context())
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("queue counts %v (%v), want %v", got, err, want)
		}
	}
	check()
	rewriteSchemaExec(t, s.db, `UPDATE nodes SET ready_at=2 WHERE team='default' AND run_id='live' AND node_id='waiting'`)
	want["waiting"], want["ready"] = 0, 2
	check()
}
