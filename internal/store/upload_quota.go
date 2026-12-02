package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type uploadQuotaDimension struct {
	id, quota, period, limitName, unit string
	amount, ceiling                    int64
}

func uploadQuotaDimensions(id, run, period string, bytes, objects int64) []uploadQuotaDimension {
	return []uploadQuotaDimension{
		{id: id, quota: "storage", period: period, amount: bytes, limitName: storageLimitBytesPerMonth, unit: "bytes"},
		{id: "run-bytes:" + id, quota: "storage.run.bytes:" + run, amount: bytes, limitName: storageLimitBytesPerRun, unit: "bytes"},
		{id: "run-objects:" + id, quota: "storage.run.objects:" + run, amount: objects, limitName: storageLimitObjectsPerRun, unit: "objects"},
	}
}

// safety: dimensions always lock monthly bytes before run bytes and objects.
// Durable holds keep concurrent transfers from spending the same run capacity.
func reserveUploadQuotaDimensionTx(ctx context.Context, tx *storeTx, team Team, d uploadQuotaDimension, expires time.Time) error {
	period, err := applyStorageQuotaDimensionTx(ctx, tx, team, d, true)
	if err != nil {
		return err
	}
	_, err = tx.execContext(ctx, `INSERT INTO quota_reservations(team,id,quota,period,amount,expires_at,state) VALUES (?,?,?,?,?,?,'held')`, team, d.id, d.quota, period, d.amount, expires.UnixNano())
	return err
}

func applyStorageQuotaDimensionTx(ctx context.Context, tx *storeTx, team Team, d uploadQuotaDimension, reserve bool) (string, error) {
	if _, err := tx.execContext(ctx, `INSERT INTO quota_admission(team,quota,period,updated_at) VALUES (?,?,?,?) ON CONFLICT(team,quota) DO NOTHING`, team, d.quota, d.period, tx.now(ctx).UnixNano()); err != nil {
		return "", err
	}
	var prior string
	var used, reserved int64
	var now time.Time
	const quotaRow = "SELECT period,used FROM quota_admission WHERE team=? AND quota=?"
	row := tx.queryRowWithClock(ctx, &now, quotaRow+tx.forUpdate(), team, d.quota)
	if err := row.Scan(&prior, &used); err != nil {
		return "", err
	}
	if d.quota == "storage" {
		d.period = now.Format("2006-01")
	}
	if prior != d.period {
		used = 0
	}
	// safety: period rollover and held reservations use the same time sampled under the quota lock.
	var firstExpiry sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount) FILTER (WHERE period=? AND expires_at>?),0),MIN(expires_at)
 FROM quota_reservations WHERE team=? AND quota=? AND state='held'`, d.period, now.UnixNano(), team, d.quota).Scan(&reserved, &firstExpiry); err != nil {
		return "", err
	}
	if used < 0 || reserved < 0 || used > math.MaxInt64-reserved || d.amount > math.MaxInt64-used-reserved {
		return "", authorityError(apierr.Conflict, "storage quota overflow")
	}
	if d.amount > 0 && d.ceiling > 0 && d.amount > d.ceiling-used-reserved {
		policy, err := storageQuotaForTeamTx(ctx, tx, team)
		if err != nil {
			return "", err
		}
		tier := policy.Tier
		if tier == "" {
			tier = "operator override"
		}
		return "", &StorageQuotaError{Principal: string(team), Tier: tier, Limit: d.limitName, Unit: d.unit, Used: used + reserved, Allowed: d.ceiling, Requested: d.amount}
	}
	releaseAt := tx.now(ctx).UnixNano()
	// safety: a new hold takes the same quota lock, so only a hold already seen can expire before release.
	if firstExpiry.Valid && firstExpiry.Int64 <= releaseAt {
		if _, err := tx.execContext(ctx, "UPDATE quota_reservations SET state='released' WHERE team=? AND quota=? AND state='held' AND expires_at<=?", team, d.quota, releaseAt); err != nil {
			return "", err
		}
	}
	if reserve {
		reserved += d.amount
	} else {
		used += d.amount
	}
	_, err := tx.execContext(ctx, "UPDATE quota_admission SET period=?,used=?,reserved=?,updated_at=? WHERE team=? AND quota=?", d.period, used, reserved, tx.now(ctx).UnixNano(), team, d.quota)
	return d.period, err
}

func preparedExemptionQuota(run string) string { return "storage.prepared:" + run }

// safety: the first prepared upload of a run claims the run's one exemption by naming its reservation in the row's
// period, so later uploads from the same planning token are charged in full even after an abort.
func claimPreparedExemptionTx(ctx context.Context, tx *storeTx, team Team, run, reservation string, bytes int64) (int64, error) {
	if _, err := tx.execContext(ctx, `INSERT INTO quota_admission(team,quota,period,used,updated_at) VALUES (?,?,?,?,?) ON CONFLICT(team,quota) DO NOTHING`,
		team, preparedExemptionQuota(run), reservation, min(bytes, limits.PreparedPipelineBytes), tx.now(ctx).UnixNano()); err != nil {
		return 0, err
	}
	return preparedExemptionTx(ctx, tx, team, run, reservation)
}

// safety: commit reads the exemption back by reservation, so only the upload that claimed it settles quota-free.
func preparedExemptionTx(ctx context.Context, tx *storeTx, team Team, run, reservation string) (int64, error) {
	var exempt int64
	err := tx.QueryRowContext(ctx, "SELECT used FROM quota_admission WHERE team=? AND quota=? AND period=?", team, preparedExemptionQuota(run), reservation).Scan(&exempt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return exempt, err
}
