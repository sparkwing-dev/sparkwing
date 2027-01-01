package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
)

func schemaBaselineDigest() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ReplaceAll(schemaNeutral, "\r\n", "\n"))))
}

func verifySchemaBaseline(ctx context.Context, tx *storeTx, path string) error {
	recorded, err := recordedBaselineDigestTx(ctx, tx, expectedSchemaVersion)
	if err != nil {
		return err
	}
	if expected := schemaBaselineDigest(); recorded != expected {
		return schemaBaselineMismatchError(recorded, expected, path)
	}
	return tx.operator.refusePendingOIDCScrubTx(ctx, tx)
}

func (o *Operator) refusePendingOIDCScrubTx(ctx context.Context, tx *storeTx) error {
	var pending bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_privacy_migrations WHERE completed=0
AND EXISTS(SELECT 1 FROM audit_events WHERE kind='oidc.minted'))`).Scan(&pending); err != nil {
		return fmt.Errorf("read OIDC audit scrub state: %w", err)
	}
	if pending {
		return errPendingOIDCScrub
	}
	return nil
}
