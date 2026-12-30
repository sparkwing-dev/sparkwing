package controller

import (
	"context"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/store"
)

const controllerRecoveryBatch = 500

func (s *Server) reconcileOwnedRuns(ctx context.Context) {
	if _, err := reconcileControllerRuns(ctx, s.operator); err != nil {
		s.logger.Error("controller run recovery failed", "err", err)
	}
}

func reconcileControllerRuns(ctx context.Context, operator store.OperatorStore) (int, error) {
	count, after := 0, ""
	var failures error
	for {
		if err := ctx.Err(); err != nil {
			return count, errors.Join(failures, err)
		}
		page, err := operator.ReconcileControllerRuns(ctx, after, controllerRecoveryBatch)
		count += len(page)
		failures = errors.Join(failures, err)
		if len(page) < controllerRecoveryBatch {
			return count, failures
		}
		after = page[len(page)-1].RunID
	}
}
