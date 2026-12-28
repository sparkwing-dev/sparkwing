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
	var held, running wingwire.HostResources
	for _, holder := range state.Holders {
		if holder.RunID == a.parentRun && holder.ParticipantID == a.participant {
			held = holder.Resources
		}
		running.Cores += holder.Resources.Cores
		running.MemoryBytes += holder.Resources.MemoryBytes
	}
	if held == (wingwire.HostResources{}) {
		return
	}
	prefix := string(wingwire.NodeHostParticipant(child, ""))
	for _, waiter := range state.Waiters {
		if waiter.RunID != child || !strings.HasPrefix(waiter.ParticipantID, prefix) || len(waiter.WaitingOn) != 1 {
			continue
		}
		label, unit, parentHeld, allHeld, requested := "CPU", "cores", held.Cores, running.Cores, waiter.Resources.Cores
		amount := func(v float64) any { return v }
		switch waiter.WaitingOn[0] {
		case "cores":
		case "memory":
			label, unit, parentHeld, allHeld, requested = "memory", "memory_bytes", float64(held.MemoryBytes), float64(running.MemoryBytes), float64(waiter.Resources.MemoryBytes)
			amount = func(v float64) any { return int64(v) }
		default:
			continue
		}
		available := 0.0
		for _, resource := range state.Resources {
			if resource.Key == waiter.WaitingOn[0] {
				available = resource.Available
				break
			}
		}
		if requested <= available {
			continue
		}
		blocker := "Parent " + label + " reservation"
		if requested > available+parentHeld {
			// safety: a request above everything free or reserved starts only when nothing else runs, so any running
			// parent holds its child back whatever it reserved. A smaller one may only be waiting for another job.
			if requested <= available+allHeld {
				continue
			}
			blocker = "Parent job"
		}
		if a.held(ctx, state.AdmissionRevision) && ctx.Err() == nil {
			a.warned = true
			logger.WarnContext(ctx, blocker+" may be blocking AwaitChild",
				"parent_run", a.parentRun, "parent_job", a.parentJob, "child_run", child,
				"parent_held_"+unit, amount(parentHeld), "child_requested_"+unit, amount(requested), "available_"+unit, amount(available),
				"hint", "Provide more local "+label+" capacity, or let the parent finish after StartChild if it can proceed independently.")
		}
		return
	}
}
