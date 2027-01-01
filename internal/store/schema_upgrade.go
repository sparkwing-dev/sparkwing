package store

import (
	"context"
	"fmt"
	"slices"
	"time"
)

type schemaUpgrade struct {
	from       int
	release    string
	digest     string
	statements []string
}

const (
	schema58Digest         = "7d377ef3f474c4b8b2796c877675c41905220cedced92f7d3a73d025eb7ec4c5"
	activeConcurrencyIndex = `CREATE INDEX idx_runs_active_concurrency ON runs(team,concurrency_repository,pipeline,concurrency_ref,number DESC) WHERE concurrency_ref<>'' AND cancel_requested_at IS NULL AND finished_at IS NULL`
)

// safety: only a store at a listed version whose digest matches that release is changed; every step runs inside
// the open transaction, which holds the migrate advisory lock on PostgreSQL, so concurrent openers upgrade once.
var schemaUpgrades = []schemaUpgrade{
	{from: 58, release: "v0.92.0", digest: schema58Digest, statements: []string{
		`ALTER TABLE runs ADD COLUMN concurrency_repository TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN concurrency_ref TEXT NOT NULL DEFAULT ''`,
		activeConcurrencyIndex,
	}},
}

func schemaUpgradeFrom(version int) (schemaUpgrade, bool) {
	i := slices.IndexFunc(schemaUpgrades, func(u schemaUpgrade) bool { return u.from == version })
	if i < 0 {
		return schemaUpgrade{}, false
	}
	return schemaUpgrades[i], true
}

func upgradeSchemaTx(ctx context.Context, tx *storeTx, version int, path string) error {
	start := version
	for version < expectedSchemaVersion {
		step, ok := schemaUpgradeFrom(version)
		if !ok {
			return schemaMismatchError(version, path)
		}
		recorded, err := recordedBaselineDigestTx(ctx, tx, version)
		if err != nil {
			return err
		}
		if recorded != step.digest {
			return schemaUpgradeDigestError(step, recorded, path)
		}
		if err := tx.operator.refusePendingOIDCScrubTx(ctx, tx); err != nil {
			return err
		}
		if version == start && tx.dialect == DialectSQLite && path != "" {
			if err := backupSQLiteBeforeUpgrade(ctx, path, version); err != nil {
				return err
			}
		}
		for _, statement := range step.statements {
			translated, err := translateSchema(statement, tx.dialect)
			if err == nil {
				_, err = tx.execContext(ctx, translated)
			}
			if err != nil {
				return fmt.Errorf("upgrade store schema %d to %d: %w; the store is unchanged", version, version+1, err)
			}
		}
		next := schemaBaselineDigest()
		if version+1 < expectedSchemaVersion {
			following, ok := schemaUpgradeFrom(version + 1)
			if !ok {
				return schemaMismatchError(version+1, path)
			}
			next = following.digest
		}
		if _, err := tx.execContext(ctx, `UPDATE sparkwing_schema_version SET version = ?, applied_at = ?, baseline_digest = ? WHERE version = ?`,
			version+1, time.Now().UnixNano(), next, version); err != nil {
			return fmt.Errorf("record store schema %d: %w", version+1, err)
		}
		version++
	}
	return nil
}

func recordedBaselineDigestTx(ctx context.Context, tx *storeTx, version int) (string, error) {
	var recorded string
	if err := tx.QueryRowContext(ctx, `SELECT baseline_digest FROM sparkwing_schema_version WHERE version = ?`, version).Scan(&recorded); err != nil {
		return "", fmt.Errorf("read schema baseline digest: %w", err)
	}
	return recorded, nil
}
