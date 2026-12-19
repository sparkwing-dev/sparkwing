package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

type runCancellationObserver func(context.Context, Team, string) error

type cancellationDelivery uint8

const (
	requireCancellationNotice cancellationDelivery = iota
	reconcileCancellationNotice
)

type runCancellationKey struct {
	team  Team
	runID string
}

type runCancellationNotice struct {
	runCancellationKey
	delivery cancellationDelivery
}

// SetRunCancellationObserver replaces the observer of committed run cancellation.
// Register it before starting workers. A nil observer disables notifications.
func (s *Store) SetRunCancellationObserver(observe func(context.Context, Team, string) error) {
	if observe == nil {
		s.runCancellations.Store(nil)
		return
	}
	observer := runCancellationObserver(observe)
	s.runCancellations.Store(&observer)
}

func (t *storeTx) recordRunCancellation(team Team, runID string, delivery cancellationDelivery) {
	key := runCancellationKey{team, runID}
	for i, notice := range t.cancelledRuns {
		if notice.runCancellationKey == key {
			if delivery == requireCancellationNotice {
				t.cancelledRuns[i].delivery = delivery
			}
			return
		}
	}
	t.cancelledRuns = append(t.cancelledRuns, runCancellationNotice{key, delivery})
}

func (t *storeTx) notifyRunCancellations() error {
	if len(t.cancelledRuns) == 0 {
		return nil
	}
	observer := t.store.runCancellations.Load()
	if observer == nil {
		return nil
	}
	var result error
	ctx := context.WithoutCancel(t.ctx)
	for _, notice := range t.cancelledRuns {
		err := (*observer)(ctx, notice.team, notice.runID)
		if err != nil && notice.delivery == reconcileCancellationNotice {
			slog.WarnContext(ctx, "machine cancellation deferred to reconciliation", "team", notice.team, "run", notice.runID, "err", err)
			continue
		}
		result = errors.Join(result, err)
	}
	if result != nil {
		return &runCancellationNotificationError{result}
	}
	return nil
}

type runCancellationNotificationError struct{ cause error }

func (e *runCancellationNotificationError) Error() string {
	return fmt.Sprintf("store: run cancellation committed; notification failed: %v", e.cause)
}

func (e *runCancellationNotificationError) Unwrap() error { return e.cause }

func isRunCancellationNotificationError(err error) bool {
	var committed *runCancellationNotificationError
	return errors.As(err, &committed)
}
