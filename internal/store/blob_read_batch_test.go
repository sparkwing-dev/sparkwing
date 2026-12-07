package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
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
	s.testOnlyExec(t, "UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='reader'", []byte(`{"id":"reader","deps":["job","active","second"]}`))
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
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
			sources = append(sources, edge.Source.NodeID)
		}
		slices.Sort(sources)
		if !slices.Equal(sources, []string{"job", "second"}) {
			t.Fatalf("only the selected producers may contribute edges, got %v", sources)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
