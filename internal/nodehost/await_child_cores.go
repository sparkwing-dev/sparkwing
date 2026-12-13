package nodehost

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type awaitChildCores struct {
	parentRun, parentJob, participant string
	queue                             func(context.Context) (wingwire.QueueState, error)
	held                              func(context.Context, uint64) bool
	mu                                sync.Mutex
	nextProbe                         time.Time
	warned                            bool
}

func (a *awaitChildCores) check(ctx context.Context, logger *slog.Logger, child string) {
	if ctx.Err() != nil || !a.mu.TryLock() {
		return
	}
	defer a.mu.Unlock()
	now := time.Now()
	if a.warned || now.Before(a.nextProbe) {
		return
	}
	a.nextProbe = now.Add(5 * time.Second)
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	state, err := a.queue(ctx)
	if err != nil {
		return
	}
	var held, available float64
	for _, holder := range state.Holders {
		if holder.RunID == a.parentRun && holder.ParticipantID == a.participant {
			held = holder.Resources.Cores
			break
		}
	}
	if held <= 0 {
		return
	}
	for _, resource := range state.Resources {
		if resource.Key == "cores" {
			available = resource.Available
			break
		}
	}
	prefix := string(wingwire.NodeHostParticipant(child, ""))
	for _, waiter := range state.Waiters {
		if waiter.RunID != child || !strings.HasPrefix(waiter.ParticipantID, prefix) ||
			len(waiter.WaitingOn) != 1 || waiter.WaitingOn[0] != "cores" {
			continue
		}
		requested := waiter.Resources.Cores
		if requested <= available || requested > available+held {
			continue
		}
		if a.held(ctx, state.AdmissionRevision) && ctx.Err() == nil {
			a.warned = true
			logger.WarnContext(ctx, "Parent CPU reservation may be blocking AwaitChild",
				"parent_run", a.parentRun, "parent_job", a.parentJob, "child_run", child,
				"parent_held_cores", held, "child_requested_cores", requested, "available_cores", available,
				"hint", "Provide more local CPU capacity, or let the parent finish after StartChild if it can proceed independently.")
		}
		return
	}
}
