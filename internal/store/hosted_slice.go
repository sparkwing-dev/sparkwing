package store

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

const hostedSliceEnv = "SPARKWING_HOSTED_SLICE_SECONDS"

func configuredHostedSlice(dialect Dialect) (int64, error) {
	if dialect != DialectPostgres {
		return SliceSeconds, nil
	}
	switch os.Getenv(hostedSliceEnv) {
	case "", "60":
		return SliceSeconds, nil
	case "120":
		return 120, nil
	case "180":
		return 180, nil
	default:
		return 0, fmt.Errorf("%s must be 60, 120, or 180", hostedSliceEnv)
	}
}

func (s *Store) reservationSeconds(unit capability.UnitKind, cloud bool) int64 {
	if cloud && unit == capability.UnitNode && s.dialect == DialectPostgres {
		return max(s.hostedSliceSeconds, SliceSeconds)
	}
	return SliceSeconds
}

// safety: a longer initial reservation funds execution. Bootstrap authority keeps its preparation deadline.
func (s *Store) bootstrapSliceBound(c capability.Capability, now time.Time) time.Time {
	if s.dialect == DialectPostgres && c.Unit == capability.UnitNode && c.Delivery == capability.DeliveryBootstrap &&
		c.Billing != nil && c.Billing.Metered && c.Billing.ExecutorClass == TierCloud {
		return now.Add(SliceSeconds * time.Second)
	}
	return time.Time{}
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
