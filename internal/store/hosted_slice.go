package store

import (
	"fmt"
	"os"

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
