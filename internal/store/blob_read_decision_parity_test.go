package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestBlobReadSetDecisionsMatchLegacy(t *testing.T) {
	s, records, owner := blobRecordFixture(t)
	checkBlobReadSetDecisions(t, s, records, owner)
}

func CheckPostgresBlobReadSetDecisionsForTest(t *testing.T, s *Store) {
	t.Helper()
	s, records, owner := postgresBlobRecordFixture(t, s)
	checkBlobReadSetDecisions(t, s, records, owner)
}

func checkBlobReadSetDecisions(t *testing.T, s *Store, records *blobRecords, owner blob.UploadIntent) {
	t.Helper()
	ctx := t.Context()
	consumer := addBlobJob(t, s, owner, "consumer")
	expired := addBlobJob(t, s, owner, "expired-consumer")
	if _, err := records.CommitRecord(ctx, blobOutputRequest(owner)); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(53, 120))
	var now int64
	if err := s.inTxOnce(ctx, func(tx *storeTx) error {
		now = tx.now(ctx).UnixNano()
		return tx.err
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 48 {
		s.testOnlyExec(t, `INSERT INTO blob_records
(team,kind,scope,name,digest,run_id,node_id,attempt,generation,repo_key,ref_scope,uploader_principal,provenance,
source_identity_json,source_kind,source_run_id,source_node_id,source_attempt,source_generation,
verified_ref,verified_default_branch,source_sha,ref_facts_json,pipeline,created_at,expires_at)
SELECT team,kind,scope,?,digest,run_id,node_id,attempt,generation,?,ref_scope,uploader_principal,provenance,
source_identity_json,source_kind,source_run_id,source_node_id,source_attempt,source_generation,
verified_ref,verified_default_branch,source_sha,ref_facts_json,pipeline,created_at,?
FROM blob_records WHERE team='a' AND run_id='run' AND kind='output' AND name='result'`,
			fmt.Sprintf("history-%d", i), []string{"gh:1", "gh:2", "gh:99"}[rng.IntN(3)], now+int64(time.Minute)*int64(rng.IntN(60)-30))
	}

	var randomized, unexpired int
	if err := s.queryRow(ctx, `SELECT COUNT(*),COALESCE(SUM(CASE WHEN expires_at>? THEN 1 ELSE 0 END),0)
FROM blob_records WHERE team='a' AND name LIKE 'history-%'`, now).Scan(&randomized, &unexpired); err != nil {
		t.Fatal(err)
	}
	if randomized != 48 || unexpired == 0 || unexpired == randomized {
		t.Fatalf("seeded %d randomized records with %d unexpired, want 48 records with mixed expiry", randomized, unexpired)
	}

	check := func(name string, reader blob.UploadIntent, want bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			team := Team(reader.Identity.Team)
			for _, writeCheck := range []bool{false, true} {
				target := capability.DataTarget{Operation: capability.DataRecord, Digest: string(reader.Digest), RecordKind: string(blob.KindOutput)}
				run := func(legacy bool) error {
					return s.inTxOnce(ctx, func(tx *storeTx) error {
						if writeCheck && !legacy {
							return checkBlobDataWriteTx(ctx, tx, team, reader.Authority, target)
						}
						a, err := resolveBlobAuthorityTx(ctx, tx, team, reader.Authority, capability.DataWrite)
						if err != nil {
							return err
						}
						if !legacy {
							return (&blobRecords{tenant: &Tenant{s: s, team: team}}).authorizeDigestTx(ctx, tx, a, blob.KindOutput, reader.Digest)
						}
						return legacyBlobWriteDecision(ctx, tx, a, reader.Digest, writeCheck)
					})
				}
				old, current := run(true), run(false)
				if (old == nil) != want || (current == nil) != want {
					t.Fatalf("write check %t, expected allowed %t: legacy %v, current %v", writeCheck, want, old, current)
				}
				if old != nil && (!blobParityRefusal(old) || !blobParityRefusal(current)) {
					t.Fatalf("write check %t returned unexpected errors: legacy %v, current %v", writeCheck, old, current)
				}
			}
		})
	}

	check("uploader", owner, true)
	check("same run unrelated", consumer, false)
	finishBlobRecordJob(t, records, owner)
	s.testOnlyExec(t, "UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='consumer'", []byte(`{"id":"consumer","deps":["job"]}`))
	check("same run dependency", consumer, true)

	sameRepo := addBlobParityReader(t, s, consumer, "a", "same-repo", "gh:1", 2)
	otherRepo := addBlobParityReader(t, s, consumer, "a", "other-repo", "gh:2", 3)
	otherTeam := addBlobParityReader(t, s, consumer, "b", "other-team", "gh:1", 1)
	s.testOnlyExec(t, "INSERT INTO pipeline_success_pins(team,pipeline,run_id,finished_at) VALUES ('a','ci','run',?) ON CONFLICT(team,pipeline) DO UPDATE SET run_id=excluded.run_id,finished_at=excluded.finished_at", now)
	check("same repository pinned reference", sameRepo, true)
	check("another repository", otherRepo, false)
	check("another team", otherTeam, false)

	s.testOnlyExec(t, "UPDATE blob_records SET expires_at=? WHERE team='a' AND run_id='run' AND kind='output' AND name='result'", now-1)
	check("expired record with success pin", sameRepo, true)
	s.testOnlyExec(t, "DELETE FROM pipeline_success_pins WHERE team='a' AND pipeline='ci'")
	check("record that lost its success pin", sameRepo, false)
	check("expired record", consumer, false)
	s.testOnlyExec(t, "UPDATE blob_records SET expires_at=NULL WHERE team='a' AND run_id='run' AND kind='output' AND name='result'")
	s.testOnlyExec(t, "UPDATE runs SET cancel_requested_at=? WHERE team='a' AND id='same-repo'", now)
	check("cancelled run", sameRepo, false)
	s.testOnlyExec(t, "UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='expired-consumer'", []byte(`{"id":"expired-consumer","deps":["job"]}`))
	check("caller before expiry", expired, true)
	var body []byte
	if err := s.queryRow(ctx, "SELECT authority_json FROM capabilities WHERE team='a' AND prefix=?", expired.Authority.CapabilityRef).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var record CapabilityRecord
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	expiry := time.Unix(0, now).Add(-time.Second).UTC()
	record.Value.IssuedAt = expiry.Add(-time.Second)
	record.Value.ExpiresAt = &expiry
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, "UPDATE capabilities SET created_at=?,expires_at=?,authority_json=? WHERE team='a' AND prefix=?", record.Value.IssuedAt.UnixNano(), expiry.UnixNano(), body, expired.Authority.CapabilityRef)
	check("expired caller", expired, false)
	if err := s.inTxOnce(ctx, func(tx *storeTx) error {
		return tx.operator.revokeAuthorityTx(ctx, tx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: consumer.Authority.CapabilityRef})
	}); err != nil {
		t.Fatal(err)
	}
	check("revoked caller", consumer, false)
}

func blobParityRefusal(err error) bool {
	var transition *ErrIllegalTransition
	return errors.Is(err, blob.ErrDigestNotReadable) || refusal(err) ||
		errors.As(err, &transition) && transition.Reason == ReasonHolderRights
}

func legacyBlobWriteDecision(ctx context.Context, tx *storeTx, a blobActor, digest blob.Digest, writeCheck bool) error {
	team := Team(a.capability.Team)
	if writeCheck {
		if _, err := requireBlobTx(ctx, tx, team, digest); err != nil {
			return err
		}
	}
	own, err := readOwnBlobReceiptTx(ctx, tx, a.source, digest)
	if err != nil {
		return err
	}
	req := blob.EdgeRequest{TargetKind: blob.KindOutput, Authority: a.authority, Digest: digest, OwnReceipt: own}
	if writeCheck && own.Set {
		return nil
	}
	if !writeCheck && blob.OwnReceiptAuthorizes(req) {
		_, err := requireBlobTx(ctx, tx, team, digest)
		return err
	}
	rows, err := tx.queryContext(ctx, legacyBlobReadCandidatesSQL, team, a.authority.Repo, tx.now(ctx).UnixNano(), digest, digest, digest)
	if err != nil {
		return err
	}
	var candidates []blobReadCandidate
	for rows.Next() {
		candidate, err := scanBlobReadCandidate(rows)
		if err != nil {
			return errors.Join(err, rows.Close())
		}
		candidates = append(candidates, candidate)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	req.ReadSet.Reader = a.authority.Attempt.Value
	for _, candidate := range candidates {
		edge, allowed, err := blobCandidateEdgeTx(ctx, tx, a, candidate)
		if err != nil {
			return err
		}
		if allowed {
			edge.Reader, edge.Source, edge.Digest = req.ReadSet.Reader, candidate.source.Attempt.Value, digest
			edge.Record = blob.RecordKey{Team: string(team), Kind: candidate.kind, Name: candidate.name, Scope: blob.Scope{
				Repo: runspec.RepoKey(candidate.repo), Ref: candidate.facts.Scope, Pipeline: candidate.pipeline, Job: candidate.source.Attempt.Value.NodeID,
			}}
			req.ReadSet.Edges = append(req.ReadSet.Edges, edge)
		}
	}
	if writeCheck {
		if len(req.ReadSet.Edges) == 0 {
			return blob.ErrDigestNotReadable
		}
		return nil
	}
	if err := blob.AuthorizeEdge(req); err != nil {
		return err
	}
	_, err = requireBlobTx(ctx, tx, team, digest)
	return err
}

func addBlobParityReader(t *testing.T, s *Store, original blob.UploadIntent, team, run, repo string, number int) blob.UploadIntent {
	t.Helper()
	var c capability.Capability
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		p, err := tx.ResolveAuthority(t.Context(), capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: original.Authority.CapabilityRef})
		c = p.Capability
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if team != c.Team {
		root := authorityRoot("other-team-root", team)
		authorityPersist(t, s, root)
		c.Parent = &capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
		s.testOnlyExec(t, "INSERT INTO blobs(team,digest,size,created_at) SELECT ?,digest,size,created_at FROM blobs WHERE team='a' AND digest=?", team, original.Digest)
	}
	const node = "consumer"
	c.Team, c.Prefix = team, run+"-claim"
	c.Billing.PayerTeam = team
	c.Digest = sha256.Sum256([]byte(c.Prefix))
	c.Binding.RunID, c.Data.RunID, c.Data.RepositoryKey = run, run, repo
	unitID, err := encodeAwardUnit(UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(run), NodeID: node})
	if err != nil {
		t.Fatal(err)
	}
	c.UnitID = unitID
	s.testOnlyExec(t, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,
intake_mode,created_principal,created_at,log_retention_class,log_retention_days)
SELECT ?,?,?,'reader','running',request_json,request_hash,request_sealed_at,?,dispatch,intake_mode,
created_principal,created_at,log_retention_class,log_retention_days FROM runs WHERE team='a' AND id='run'`, team, run, number, repo)
	authorityPersist(t, s, c)
	s.testOnlyExec(t, `INSERT INTO nodes(team,run_id,node_id,status,claimed_by,capability_prefix,generation,attempt,
lease_expires_at,started_at,spec_json,execution_json)
SELECT ?,?,node_id,status,claimed_by,?,generation,attempt,lease_expires_at,started_at,?,execution_json
FROM nodes WHERE team='a' AND run_id='run' AND node_id='consumer'`,
		team, run, c.Prefix, []byte(`{"id":"consumer","pipeline_refs":[{"pipeline":"ci","job":"job"}]}`))
	s.testOnlyExec(t, `INSERT INTO node_attempts(team,run_id,node_id,attempt,generation,holder,capability_prefix,
executor_kind,executor_name,executor_location,started_at)
SELECT ?,?,node_id,attempt,generation,holder,?,executor_kind,executor_name,executor_location,started_at
FROM node_attempts WHERE team='a' AND run_id='run' AND node_id='consumer'`, team, run, c.Prefix)
	reader := original
	reader.Authority.CapabilityRef = c.Prefix
	reader.Authority.Repo = runspec.RepoKey(repo)
	reader.Authority.Attempt.Value.Team = team
	reader.Authority.Attempt.Value.RunID = run
	reader.Identity.Team, reader.Identity.RunID, reader.Identity.CapabilityRef = team, run, c.Prefix
	reader.Identity.Attempt = reader.Authority.Attempt
	return reader
}
