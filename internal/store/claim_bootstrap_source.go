package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// ReadBootstrapClaimSpec reads the accepted source policy for an opted-in hosted launcher.
func (t *Tenant) ReadBootstrapClaimSpec(ctx context.Context, runID string) (ClaimRunDocuments, *runspec.Spec, error) {
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return ClaimRunDocuments{}, nil, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginTx.
	if tx.dialect == DialectPostgres {
		docs, projected, err := readBootstrapClaimSpecTx(ctx, tx, t.team, runID)
		if projected != nil || err != nil {
			return docs, projected, err
		}
	}
	docs, err := readClaimRunDocumentsTx(ctx, tx, t.team, runID, "")
	return docs, nil, err
}

// safety: the bootstrap uses the stored source projection. Full scheduling validation does not
// authenticate it; the Pod compares the bootstrap with the full exchange award.
func readBootstrapClaimSpecTx(ctx context.Context, tx *storeTx, team Team, runID string) (ClaimRunDocuments, *runspec.Spec, error) {
	var docs ClaimRunDocuments
	var request, projection []byte
	err := tx.QueryRowContext(ctx, `SELECT request_json,claim_spec_json FROM runs WHERE team=? AND id=?`, team, runID).Scan(&request, &projection)
	if errors.Is(err, sql.ErrNoRows) {
		return docs, nil, notFound("run", runID)
	}
	if err != nil {
		return docs, nil, err
	}
	policy, err := decodeClaimSpec(projection)
	if err != nil || policy == nil || policy.AwardEngine == nil || policy.Resolved.Settings.Options == nil {
		return docs, nil, err
	}
	if err := decodeRunRequest(tx.store, team, runID, request, &docs.Request); err != nil {
		return docs, nil, persistedRunError(err)
	}
	if docs.Request.Hash == "" || docs.Request.Hash != policy.AwardRequestHash {
		return docs, nil, nil
	}
	projected := &runspec.Spec{Request: docs.Request, Resolved: runspec.Resolved{
		DefaultBranch: policy.Resolved.DefaultBranch,
		Settings:      runspec.ExecutionSettings{Options: *policy.Resolved.Settings.Options},
	}}
	if err := json.Unmarshal(policy.AwardEngine, &projected.Resolved.Engine); err != nil {
		return docs, nil, persistedRunError(err)
	}
	return docs, projected, nil
}
