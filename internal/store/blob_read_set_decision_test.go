package store

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestBlobReadSetBulkEvaluationMatchesIndividualCandidates(t *testing.T) {
	s, records, owner := blobRecordFixture(t)
	ctx := t.Context()
	if _, err := records.CommitRecord(ctx, blobOutputRequest(owner)); err != nil {
		t.Fatal(err)
	}
	other := addBlobJob(t, s, owner, "consumer")
	var actors []blobActor
	for _, intent := range []blob.UploadIntent{owner, other} {
		err := s.inTxOnce(ctx, func(tx *storeTx) error {
			a, err := resolveBlobAuthorityTx(ctx, tx, "a", intent.Authority, capability.DataRead)
			if err == nil {
				actors = append(actors, a)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, producerDone := range []bool{false, true} {
		if producerDone {
			finishBlobRecordJob(t, records, owner)
			rewriteSchemaExec(t, s.db, "UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='consumer'", []byte(`{"id":"consumer","deps":["job"]}`))
		}
		err := s.inTxOnce(ctx, func(tx *storeTx) error {
			for _, a := range actors {
				for _, repo := range []runspec.RepoKey{a.authority.Repo, "gh:999"} {
					probe := a
					probe.authority.Repo = repo
					got, err := blobReadSetTx(ctx, tx, probe, owner.Digest)
					if err != nil {
						return err
					}
					rows, err := tx.queryContext(ctx, blobReadCandidatesQuery(tx.dialect, blobReadCandidatesSQL), blobReadCandidateArgs(probe.capability.Team, owner.Digest, probe.authority.Repo, tx.now(ctx).UnixNano())...)
					if err != nil {
						return err
					}
					var candidates []blobReadCandidate
					for rows.Next() {
						c, err := scanBlobReadCandidate(rows)
						if err != nil {
							return errors.Join(err, rows.Close())
						}
						candidates = append(candidates, c)
					}
					if err := errors.Join(rows.Err(), rows.Close()); err != nil {
						return err
					}
					want := map[blob.EdgeKind]int{}
					for _, c := range candidates {
						edge, allowed, err := blobCandidateEdgeTx(ctx, tx, probe, c)
						if err != nil {
							return err
						}
						if allowed {
							want[edge.Kind]++
						}
					}
					have := map[blob.EdgeKind]int{}
					for _, edge := range got.Edges {
						have[edge.Kind]++
					}
					if !reflect.DeepEqual(have, want) {
						t.Errorf("producer done %t, repo %s, caller %s: got %v, want %v", producerDone, repo, a.source.Attempt.Value.NodeID, have, want)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
