package jobs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

// perf: the three check classes and the wall time each promises. A tier that
// outgrows its class warns on the budget instead of growing quietly until
// somebody measures the hooks again.
const (
	preCommitBudget  = 3 * time.Second
	prePushBudget    = time.Minute
	releaseCutBudget = 10 * time.Minute
)

const budgetStepID = "budget"

type stepTiming struct {
	id   string
	took time.Duration
}

type tierBudget struct {
	checks   *queuedChecks
	head     sparkwing.Ref[landHead]
	tier     string
	limit    time.Duration
	scopeOf  scopeFunc
	declared []sparkwing.WorkDep

	mu       sync.Mutex
	first    time.Time
	last     time.Time
	steps    []stepTiming
	stepFail bool
}

func newTierBudget(tier string, limit time.Duration) *tierBudget {
	return &tierBudget{tier: tier, limit: limit}
}

// safety: the scope is the tier's own, so the verdict counts the files the tier
// judged rather than a second reading of the change.
func (b *tierBudget) over(scopeOf scopeFunc) *tierBudget {
	b.scopeOf = scopeOf
	return b
}

// safety: -1 says the tier could not size its change, which the verdict line
// leaves out rather than reporting a count it does not have.
func (b *tierBudget) changedGoFiles(ctx context.Context) (int, string) {
	if b.scopeOf == nil {
		return -1, ""
	}
	files, scope, err := b.scopeOf(ctx, "Go file(s)", existingGoFiles)
	if err != nil {
		return -1, ""
	}
	return len(files), scope
}

// safety: wrapping is the only way a step enters the budget, so a step
// declared with sparkwing.Step directly is one the verdict never sees. The
// tier tests fail a step the budget does not cover.
func (b *tierBudget) step(w *sparkwing.Work, id string, fn func(context.Context) error) *sparkwing.WorkStep {
	fn = b.checks.wrap("fast/"+id, b.head, fn)
	step := sparkwing.Step(w, id, func(ctx context.Context) error {
		return b.measure(ctx, id, fn)
	})
	b.declared = append(b.declared, step)
	return step
}

func budgetValueStep[T any](b *tierBudget, w *sparkwing.Work, id string, fn func(context.Context) (T, error)) *sparkwing.WorkStep {
	fn = checkedValue(b.checks, "fast/"+id, b.head, fn)
	step := sparkwing.Step(w, id, func(ctx context.Context) (T, error) {
		var value T
		err := b.measure(ctx, id, func(ctx context.Context) (err error) {
			value, err = fn(ctx)
			return err
		})
		return value, err
	})
	b.declared = append(b.declared, step)
	return step
}

func (b *tierBudget) measure(ctx context.Context, id string, fn func(context.Context) error) error {
	started := time.Now()
	err := fn(ctx)
	b.record(id, started, time.Now(), err)
	return err
}

// safety: Finally is what makes the verdict run after a fail-fast cancellation
// too, and the dependency on every budgeted step is what makes it run last.
func (b *tierBudget) verdict(w *sparkwing.Work) *sparkwing.WorkStep {
	return sparkwing.Step(w, budgetStepID, b.report).Needs(b.declared...).Finally()
}

func (b *tierBudget) record(id string, started, finished time.Time, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.first.IsZero() || started.Before(b.first) {
		b.first = started
	}
	if finished.After(b.last) {
		b.last = finished
	}
	b.steps = append(b.steps, stepTiming{id: id, took: finished.Sub(started)})
	if err != nil {
		b.stepFail = true
	}
}

func (b *tierBudget) report(ctx context.Context) error {
	b.mu.Lock()
	tier, limit, span := b.tier, b.limit, b.last.Sub(b.first)
	steps, stepFail := b.steps, b.stepFail
	b.mu.Unlock()

	changed, scope := b.changedGoFiles(ctx)
	line, overrun := budgetVerdict(tier, limit, span, steps, stepFail, changed)
	if line != "" {
		sparkwing.Info(ctx, "%s", line)
	}
	if overrun != "" {
		sparkwing.Warn(ctx, "%s", overrun)
	}
	// safety: a tier whose scope is empty runs every step and passes every one
	// of them without judging a line of Go. That verdict reads exactly like a
	// full pass, so it says out loud what it covered.
	if changed == 0 {
		sparkwing.Warn(ctx, "%s", emptyScopeNotice(tier, scope))
	}
	return nil
}

func emptyScopeNotice(tier, scope string) string {
	return fmt.Sprintf("%s judged no Go file: %s. This verdict covers nothing Go-side. "+
		"Work outside the scope named above is unjudged here; run `sparkwing run gate` to judge the whole tree",
		tier, scope)
}

// safety: judges the slowest check's own run time, not the span, which also counts waits for a core or a step
// slot (a 3.8 s span whose slowest check took 473 ms, on a loaded host). An overrun only warns: failing a green
// tier on time sent authors to --no-verify, which skips every check. A red tier names its failed check instead.
func budgetVerdict(tier string, limit, span time.Duration, steps []stepTiming, stepFail bool, changed int) (line, overrun string) {
	if len(steps) == 0 {
		return "", ""
	}
	slowest := steps[0]
	for _, s := range steps[1:] {
		if s.took > slowest.took {
			slowest = s
		}
	}
	took := slowest.took.Round(time.Millisecond)
	line = fmt.Sprintf("%s's slowest check %q ran %s of its %s budget; its %d checks spanned %s",
		tier, slowest.id, took, limit, len(steps), span.Round(time.Millisecond))
	if changed >= 0 {
		line += fmt.Sprintf(" over %d Go file(s)", changed)
	}
	if stepFail || slowest.took <= limit {
		return line, ""
	}
	return line, fmt.Sprintf("%s's slowest check %q ran %s, over the %s this check class promises: "+
		"make it cheaper or move it to a slower class. Every check passed, so the tier passes",
		tier, slowest.id, took, limit)
}
