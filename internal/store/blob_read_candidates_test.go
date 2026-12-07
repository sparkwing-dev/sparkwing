package store

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestBlobReadCandidatesMatchRepositoryScan(t *testing.T) {
	s, _, _ := blobRecordFixture(t)
	checkBlobReadCandidates(t, s)
}

func CheckPostgresBlobReadCandidatesForTest(t *testing.T, s *Store) {
	t.Helper()
	if s.dialect != DialectPostgres {
		t.Fatal("fixture requires PostgreSQL")
	}
	if _, err := s.exec(t.Context(), "INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(t.Context(), `INSERT INTO runs
(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,repo_display,
repo_identity,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days,finished_at)
VALUES ('a','run',1,'ci','success',?,'fixture',1,'gh:1','repo','repo','host','execute','',1,'r30',30,2)`, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	checkBlobReadCandidates(t, s)
}

func checkBlobReadCandidates(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	err := s.inTxOnce(ctx, func(tx *storeTx) error {
		rng := rand.New(rand.NewPCG(17, 53))
		digests := []string{"a", "b", "c", "d", "e"}
		for _, digest := range digests {
			if _, err := tx.execContext(ctx, "INSERT INTO blobs(team,digest,size,created_at) VALUES ('a',?,0,0)", digest); err != nil {
				return err
			}
			if _, err := tx.execContext(ctx, "INSERT INTO blob_members(team,manifest_digest,member_digest) VALUES ('a',?,'a')", digest); err != nil {
				return err
			}
		}
		if _, err := tx.execContext(ctx, "INSERT INTO pipeline_success_pins(team,pipeline,run_id,finished_at) VALUES ('a','ci','run',0)"); err != nil {
			return err
		}
		for i := range 250 {
			var manifest, run, expiry any
			if rng.IntN(2) == 0 {
				manifest = digests[rng.IntN(len(digests))]
			}
			if rng.IntN(2) == 0 {
				run = "run"
			}
			if rng.IntN(2) == 0 {
				expiry = rng.IntN(200)
			}
			kind := []string{"manifest", "output"}[rng.IntN(2)]
			repo := []string{"gh:1", "gh:2"}[rng.IntN(2)]
			_, err := tx.execContext(ctx, `INSERT INTO blob_records
(team,kind,scope,name,digest,manifest_digest,run_id,repo_key,ref_scope,uploader_principal,provenance,
source_identity_json,source_kind,source_run_id,verified_ref,verified_default_branch,ref_facts_json,created_at,expires_at)
VALUES ('a',?,'scope',?,?,?,?,?,'main','fixture','local',?,'job','run',0,0,?,0,?)`,
				kind, fmt.Sprint(i), digests[rng.IntN(len(digests))], manifest, run, repo, []byte("{}"), []byte("{}"), expiry)
			if err != nil {
				return err
			}
		}

		read := func(query string, args ...any) (map[string]int, error) {
			rows, err := tx.queryContext(ctx, query, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			got := map[string]int{}
			for rows.Next() {
				var kind, name string
				var unused [11]any
				err := rows.Scan(&kind, &name, &unused[0], &unused[1], &unused[2], &unused[3], &unused[4],
					&unused[5], &unused[6], &unused[7], &unused[8], &unused[9], &unused[10])
				if err != nil {
					return nil, err
				}
				got[kind+"/"+name]++
			}
			return got, rows.Err()
		}
		for _, repo := range []string{"gh:1", "gh:2", "gh:3"} {
			for _, digest := range append(digests, "absent") {
				want, err := read(legacyBlobReadCandidatesSQL, "a", repo, 100, digest, digest, digest)
				if err != nil {
					return err
				}
				got, err := read(blobReadCandidatesQuery(tx.dialect, blobReadCandidatesSQL), blobReadCandidateArgs("a", blob.Digest(digest), runspec.RepoKey(repo), 100)...)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("repo %s digest %s: indexed selection returned %v, want %v", repo, digest, got, want)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

const legacyBlobReadCandidatesSQL = `SELECT ` + blobReadCandidateColumns + ` FROM blob_records b
WHERE b.team=? AND b.repo_key=? AND (b.expires_at IS NULL OR b.expires_at>? OR EXISTS(
    SELECT 1 FROM pipeline_success_pins p WHERE p.team=b.team AND p.run_id=b.run_id
)) AND (b.digest=? OR b.manifest_digest=? OR EXISTS(
    SELECT 1 FROM blob_members m WHERE m.team=b.team AND m.member_digest=?
    AND (m.manifest_digest=b.manifest_digest OR (b.kind='manifest' AND m.manifest_digest=b.digest))
))`
