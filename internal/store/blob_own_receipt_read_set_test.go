package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

// Every job's empty output shares one digest, so a commit that read the digest's other records would cost a scan of
// the repository's whole history. Hiding blob_records shows which checks read them.
func TestAnOwnReceiptAuthorizesWithoutReadingTheDigestsOtherRecords(t *testing.T) {
	s, records, owner := blobRecordFixture(t)
	other := addBlobJob(t, s, owner, "other")
	errRollBack := errors.New("roll back the hidden table")
	for _, tc := range []struct {
		name        string
		intent      blob.UploadIntent
		kind        blob.Kind
		readsOthers bool
	}{
		{"the uploader commits the kind its receipt covers", owner, blob.KindOutput, false},
		{"the uploader commits a kind its receipt does not cover", owner, blob.KindPrepared, true},
		{"a job without a receipt", other, blob.KindOutput, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
				if _, err := tx.execContext(t.Context(), `ALTER TABLE blob_records RENAME TO blob_records_hidden`); err != nil {
					return err
				}
				actor, err := resolveBlobAuthorityTx(t.Context(), tx, "a", tc.intent.Authority, capability.DataWrite)
				if err != nil {
					return err
				}
				checks := map[string]error{"record commit": records.authorizeDigestTx(t.Context(), tx, actor, tc.kind, tc.intent.Digest)}
				if tc.kind == blob.KindOutput {
					target := capability.DataTarget{Operation: capability.DataRecord, Digest: string(tc.intent.Digest), RecordKind: string(tc.kind)}
					checks["data write check"] = checkBlobDataWriteTx(t.Context(), tx, "a", tc.intent.Authority, target)
				}
				for check, err := range checks {
					read := err != nil && strings.Contains(err.Error(), "blob_records")
					if tc.readsOthers && !read || !tc.readsOthers && err != nil {
						t.Errorf("%s = %v, want %s", check, err, map[bool]string{true: "a read of the hidden records", false: "allowed without reading them"}[tc.readsOthers])
					}
				}
				return errRollBack
			})
			if !errors.Is(err, errRollBack) {
				t.Fatal(err)
			}
		})
	}
}
