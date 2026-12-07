package store

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestBlobReadBatchPreservesNodeScanError(t *testing.T) {
	s, records, owner := blobRecordFixture(t)
	reader := addBlobJob(t, s, owner, "consumer")
	if _, err := records.CommitRecord(t.Context(), blobOutputRequest(owner)); err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, "ALTER TABLE nodes RENAME COLUMN disruptions TO original_disruptions")
	s.testOnlyExec(t, "ALTER TABLE nodes ADD COLUMN disruptions TEXT NOT NULL DEFAULT '0'")
	s.testOnlyExec(t, "UPDATE nodes SET disruptions='invalid' WHERE team='a' AND run_id='run' AND node_id='job'")
	err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		a, err := resolveBlobAuthorityTx(t.Context(), tx, "a", reader.Authority, capability.DataRead)
		if err != nil {
			return err
		}
		_, err = blobReadSetTx(t.Context(), tx, a, reader.Digest)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), `column index 10, name "disruptions"`) {
		t.Fatalf("want the underlying disruptions scan error, got %v", err)
	}
	err = s.inTxOnce(t.Context(), func(tx *storeTx) error {
		read := blobCandidateNodeReader(t.Context(), tx, "a", []blobReadCandidate{
			{run: "run", node: "job"},
			{run: "run", node: "consumer"},
		})
		_, err := read(runspec.NodeRef{RunID: "run", NodeID: "consumer"})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), `column index 10, name "disruptions"`) {
		t.Fatalf("the batch must return a scan error before looking up a healthy row, got %v", err)
	}
}

func CheckPostgresBlobReadBatchKeepsCandidateSnapshotForTest(t *testing.T, writer *Store, hooked func(func(string)) *Store) {
	t.Helper()
	s, records, owner := postgresBlobRecordFixture(t, writer)
	consumer := addBlobJob(t, s, owner, "consumer")
	if _, err := records.CommitRecord(t.Context(), blobOutputRequest(owner)); err != nil {
		t.Fatal(err)
	}
	finishBlobRecordJob(t, records, owner)
	s.testOnlyExec(t, "UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='consumer'", []byte(`{"id":"consumer","deps":["job"]}`))

	candidatesRead, updated := false, false
	reader := hooked(func(query string) {
		if strings.Contains(query, "WITH input(digest,member_digest)") && !strings.Contains(query, "candidate_nodes AS") {
			candidatesRead = true
		}
		if candidatesRead && !updated && strings.Contains(query, "nodes.run_id") {
			updated = true
			writer.testOnlyExec(t, "DELETE FROM blob_records WHERE team='a' AND run_id='run' AND node_id='job'")
		}
	})
	err := reader.inTxOnce(t.Context(), func(tx *storeTx) error {
		a, err := resolveBlobAuthorityTx(t.Context(), tx, "a", consumer.Authority, capability.DataRead)
		if err != nil {
			return err
		}
		set, err := blobReadSetTx(t.Context(), tx, a, consumer.Digest)
		if err != nil {
			return err
		}
		if len(set.Edges) != 1 || set.Edges[0].Kind != blob.EdgeDependency || set.Edges[0].Source.NodeID != "job" {
			t.Fatalf("candidate changed between statements: %+v", set)
		}
		return nil
	})
	if !updated || err != nil {
		t.Fatalf("candidate interleave ran=%t: %v", updated, err)
	}
}

func TestBlobReadBatchMatchesEachProducer(t *testing.T) {
	s, records, owner := blobRecordFixture(t)
	checkBlobReadBatchMatchesEachProducer(t, s, records, owner)
}

func CheckPostgresBlobReadBatchMatchesEachProducerForTest(t *testing.T, s *Store) {
	t.Helper()
	s, records, owner := postgresBlobRecordFixture(t, s)
	checkBlobReadBatchMatchesEachProducer(t, s, records, owner)
}

func checkBlobReadBatchMatchesEachProducer(t *testing.T, s *Store, records *blobRecords, owner blob.UploadIntent) {
	t.Helper()
	active := addBlobJob(t, s, owner, "active")
	second := addBlobJob(t, s, owner, "second")
	reader := addBlobJob(t, s, owner, "reader")
	for _, producer := range []blob.UploadIntent{active, second} {
		if _, err := commitTestBlob(t, records.tenant, producer); err != nil {
			t.Fatal(err)
		}
	}
	for _, producer := range []blob.UploadIntent{owner, active, second} {
		if _, err := records.CommitRecord(t.Context(), blobOutputRequest(producer)); err != nil {
			t.Fatal(err)
		}
	}
	finishBlobRecordJob(t, records, owner)
	finishBlobRecordJob(t, records, second)
	const otherRun = "pending-producer"
	s.testOnlyExec(t, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,
dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days)
SELECT team,?,number+1,pipeline,'running',request_json,request_hash,request_sealed_at,repo_key,
dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days
FROM runs WHERE team='a' AND id='run'`, otherRun)
	s.testOnlyExec(t, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json)
SELECT team,?,node_id,'pending',spec_json,execution_json FROM nodes WHERE team='a' AND run_id='run' AND node_id='job'`, otherRun)
	other := owner
	other.Identity.RunID = otherRun
	other.Identity.Attempt.Value.RunID = otherRun
	namespace, err := blob.RecordNamespace(blobOutputRequest(other).Key)
	if err != nil {
		t.Fatal(err)
	}
	source, err := json.Marshal(other.Identity)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, `INSERT INTO blob_records(team,kind,scope,name,digest,run_id,node_id,attempt,generation,repo_key,ref_scope,
uploader_principal,provenance,source_identity_json,source_kind,source_run_id,source_node_id,source_attempt,source_generation,
verified_ref,verified_default_branch,source_sha,ref_facts_json,pipeline,created_at)
SELECT team,kind,?,name,digest,?,node_id,attempt,generation,repo_key,ref_scope,
uploader_principal,provenance,?,source_kind,?,source_node_id,source_attempt,source_generation,
verified_ref,verified_default_branch,source_sha,ref_facts_json,pipeline,created_at
FROM blob_records WHERE team='a' AND run_id='run' AND node_id='job' AND kind='output'`, namespace, otherRun, source, otherRun)

	s.testOnlyExec(t, "UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='reader'", []byte(`{"id":"reader","deps":["job","active","second"]}`))
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		read := blobCandidateNodeReader(t.Context(), tx, "a", []blobReadCandidate{
			{run: "run", node: "job"},
			{run: otherRun, node: "job"},
		})
		for _, tc := range []struct {
			run    runspec.RunID
			status runstate.NodeStatus
		}{
			{"run", runstate.StatusDone},
			{otherRun, runstate.StatusPending},
		} {
			ref := runspec.NodeRef{RunID: tc.run, NodeID: "job"}
			node, err := read(ref)
			if err != nil {
				return err
			}
			if node.Ref != ref || node.Status != tc.status {
				t.Errorf("producer %v: got %v with status %s, want status %s", ref, node.Ref, node.Status, tc.status)
			}
		}

		a, err := resolveBlobAuthorityTx(t.Context(), tx, "a", reader.Authority, capability.DataRead)
		if err != nil {
			return err
		}
		set, err := blobReadSetTx(t.Context(), tx, a, reader.Digest)
		if err != nil {
			return err
		}
		var sources []string
		for _, edge := range set.Edges {
			sources = append(sources, edge.Source.RunID+"/"+edge.Source.NodeID)
		}
		slices.Sort(sources)
		if !slices.Equal(sources, []string{"run/job", "run/second"}) {
			t.Fatalf("only the selected producers may contribute edges, got %v", sources)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
