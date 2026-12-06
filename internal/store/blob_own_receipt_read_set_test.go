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
		readsOthers bool
	}{
		{"the uploader commits its own receipt", owner, false},
		{"a job without a receipt", other, true},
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
				target := capability.DataTarget{Operation: capability.DataRecord, Digest: string(tc.intent.Digest), RecordKind: string(blob.KindOutput)}
				for check, err := range map[string]error{
					"record commit":    records.authorizeDigestTx(t.Context(), tx, actor, blob.KindOutput, tc.intent.Digest),
					"data write check": checkBlobDataWriteTx(t.Context(), tx, "a", tc.intent.Authority, target),
				} {
					if read := err != nil && strings.Contains(err.Error(), "blob_records"); read != tc.readsOthers {
						t.Errorf("%s read the digest's other records = %t, want %t (err %v)", check, read, tc.readsOthers, err)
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
