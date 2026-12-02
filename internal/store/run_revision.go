package store

import (
	"database/sql"
	"errors"
)

// safety: ownerRowsRevision versions the store's owner-visible job projection for one run.
// An empty Epoch means the store has no revision for that run.
type ownerRowsRevision struct {
	Epoch    string
	Number   int64
	topology int64
}

const runRevisionQuery = `SELECT epoch,revision,topology FROM run_revisions WHERE team=? AND run_id=?`

func scanRunRevision(row rowScanner) (revision ownerRowsRevision, err error) {
	err = row.Scan(&revision.Epoch, &revision.Number, &revision.topology)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return revision, err
}
