package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

func TestBlobReadSetStatementCountDoesNotGrowWithUnselectedHistory(t *testing.T) {
	s, records, owner := blobRecordFixture(t)
	path := filepath.Join(t.TempDir(), "state.db")
	rewriteSchemaExec(t, s.db, "VACUUM INTO ?", path)
	disk, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	memory := s.db
	s.db = disk
	t.Cleanup(func() {
		s.db = memory
		if err := disk.Close(); err != nil {
			t.Error(err)
		}
	})
	checkBlobReadSetStatementCount(t, s, records, owner)
}

func CheckPostgresBlobReadSetStatementCountForTest(t *testing.T, s *Store) {
	t.Helper()
	s, records, owner := postgresBlobRecordFixture(t, s)
	checkBlobReadSetStatementCount(t, s, records, owner)
}

func postgresBlobRecordFixture(t *testing.T, s *Store) (*Store, *blobRecords, blob.UploadIntent) {
	t.Helper()
	if s.dialect != DialectPostgres {
		t.Fatal("fixture requires PostgreSQL")
	}
	s.testOnlyExec(t, "INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1),('b',1,1)")
	return blobRecordFixtureOnStore(t, s)
}

func checkBlobReadSetStatementCount(t *testing.T, s *Store, records *blobRecords, owner blob.UploadIntent) {
	t.Helper()
	ctx := t.Context()
	other := addBlobJob(t, s, owner, "consumer")
	if _, err := records.CommitRecord(ctx, blobOutputRequest(owner)); err != nil {
		t.Fatal(err)
	}
	counter := s.TestOnlyCountQueries(t)
	request := blobOutputRequest(other)
	target := capability.DataTarget{Operation: capability.DataRecord, Digest: string(request.Digest), RecordKind: string(request.Key.Kind)}
	measure := func(history int) [2]int {
		t.Helper()
		if _, err := s.exec(ctx, "DELETE FROM runs WHERE team='a' AND id LIKE 'history-%'"); err != nil {
			t.Fatal(err)
		}
		const historyRows = `WITH RECURSIVE seq(i) AS (
 VALUES (1) UNION ALL SELECT i+1 FROM seq WHERE i<?
)`
		if _, err := s.exec(ctx, historyRows+`
INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,
intake_mode,created_principal,created_at,log_retention_class,log_retention_days)
SELECT team,'history-'||CAST(i AS TEXT),i+100,pipeline,'running',request_json,request_hash,request_sealed_at,
repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days
FROM runs CROSS JOIN seq WHERE team='a' AND id='run'`, history); err != nil {
			t.Fatal(err)
		}
		if _, err := s.exec(ctx, historyRows+`
INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json)
SELECT team,'history-'||CAST(i AS TEXT),'producer-'||CAST(i AS TEXT),'pending',spec_json,execution_json
FROM nodes CROSS JOIN seq WHERE team='a' AND run_id='run' AND node_id='job'`, history); err != nil {
			t.Fatal(err)
		}
		if _, err := s.exec(ctx, historyRows+`
INSERT INTO blob_records (team,kind,scope,name,digest,run_id,node_id,attempt,generation,repo_key,ref_scope,
 uploader_principal,provenance,source_identity_json,source_kind,source_run_id,source_node_id,source_attempt,
 source_generation,verified_ref,verified_default_branch,source_sha,ref_facts_json,pipeline,created_at)
SELECT team,kind,scope,'history-'||CAST(i AS TEXT),digest,'history-'||CAST(i AS TEXT),'producer-'||CAST(i AS TEXT),attempt,generation,repo_key,ref_scope,
 uploader_principal,provenance,source_identity_json,source_kind,source_run_id,source_node_id,source_attempt,
 source_generation,verified_ref,verified_default_branch,source_sha,ref_facts_json,pipeline,created_at
FROM blob_records CROSS JOIN seq WHERE team='a' AND run_id='run' AND kind='output'`, history); err != nil {
			t.Fatal(err)
		}
		counter.Take()
		_, err := records.CommitRecord(ctx, request)
		if !errors.Is(err, blob.ErrDigestNotReadable) {
			t.Fatalf("commit with %d history rows: %v", history, err)
		}
		commit := counter.Take().Statements
		err = s.inTxOnce(ctx, func(tx *storeTx) error {
			return checkBlobDataWriteTx(ctx, tx, "a", request.Authority, target)
		})
		if !errors.Is(err, blob.ErrDigestNotReadable) {
			t.Fatalf("data-write check with %d history rows: %v", history, err)
		}
		return [2]int{commit, counter.Take().Statements}
	}
	small, large := measure(100), measure(8000)
	t.Logf("commit and data-write statements at 100 rows: %v; at 8000 rows: %v", small, large)
	for i, name := range []string{"record commit", "data-write check"} {
		if large[i] > small[i]+2 {
			t.Errorf("%s statements grew from %d to %d", name, small[i], large[i])
		}
	}
}
