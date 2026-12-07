package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

const hostedSliceEnv = "SPARKWING_HOSTED_SLICE_SECONDS"

func configuredHostedSlice(dialect Dialect) (int64, error) {
	seconds := int64(SliceSeconds)
	switch os.Getenv(hostedSliceEnv) {
	case "", "60":
	case "120":
		seconds = 120
	case "180":
		seconds = 180
	default:
		return 0, fmt.Errorf("%s must be 60, 120, or 180", hostedSliceEnv)
	}
	if dialect != DialectPostgres {
		return SliceSeconds, nil
	}
	return seconds, nil
}

func (s *Store) reservationSeconds(unit capability.UnitKind, cloud bool) int64 {
	if cloud && unit == capability.UnitNode && s.dialect == DialectPostgres {
		return max(s.hostedSliceSeconds, SliceSeconds)
	}
	return SliceSeconds
}

// safety: bootstrap and direct credentials share billing provenance, but only a direct beat can renew a longer lease.
func hostedSliceAwardTx(ctx context.Context, tx *storeTx, team Team, run string, unit capability.UnitKind, billing *capability.BillingProvenance) (bool, error) {
	if tx.dialect != DialectPostgres || unit != capability.UnitNode || billing == nil ||
		!billing.Metered || billing.ExecutorClass != TierCloud || billing.Start != capability.BillingAtStart {
		return false, nil
	}
	burst, err := burstPlacementTx(ctx, tx, team, run)
	return burst == nil && err == nil, err
}

// safety: a longer initial reservation funds execution. Bootstrap authority keeps its preparation deadline.
func bootstrapSliceBound(ctx context.Context, tx *storeTx, c capability.Capability, now time.Time) (time.Time, error) {
	if c.Delivery != capability.DeliveryBootstrap {
		return time.Time{}, nil
	}
	eligible, err := hostedSliceAwardTx(ctx, tx, Team(c.Team), c.Binding.RunID, c.Unit, c.Billing)
	if eligible {
		return now.Add(SliceSeconds * time.Second), nil
	}
	return time.Time{}, err
}

// safety: a short balance or overflow allowance can fall back; a hold or read failure cannot.
func selectReservationSlice(preferred int64, check func(int64) (bool, error)) (int64, error) {
	fallback, err := check(preferred)
	if !fallback || preferred == SliceSeconds {
		return preferred, err
	}
	_, err = check(SliceSeconds)
	return SliceSeconds, err
}

func reservationShortfall(err error) bool {
	refusal, ok := errors.AsType[*InsufficientCreditsError](err)
	return ok && refusal.Hold == ""
}
