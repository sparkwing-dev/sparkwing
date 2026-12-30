package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// Admitter acquires machine capacity under the local controller.
type Admitter interface {
	Acquire(context.Context, wingwire.AdmissionRequest, func(wingwire.Queued)) (Lease, error)
}

// Lease holds machine capacity until Release and joins ownership watching.
type Lease interface {
	Token() string
	Release() error
	Watch(func(wingwire.Cancel)) error
}

// LocalAdmission holds machine capacity under sealed settings.
type LocalAdmission struct {
	Daemon     Admitter
	Controller string
	Queued     func(context.Context, runspec.NodeRef, wingwire.Queued)
	// Hints holds what each run's host knows about its jobs; nil admits every job without any.
	Hints *JobHints
}

// JobHints is each job's rank within its run and its recent history, for the runs one process hosts.
//
// safety: the run host and the job host of one process share it, and a job the run host dispatched is admitted by
// the job host, which never sees the run's graph.
type JobHints struct {
	mu    sync.Mutex
	byRun map[string]runHints
}

type runHints struct {
	ranks   map[string]int64
	history map[string]runstate.JobHistory
}

var errComputeBusy = errors.New("machine compute is busy")

func (a *LocalAdmission) forgetHints(run string) {
	if a == nil || a.Hints == nil {
		return
	}
	a.Hints.mu.Lock()
	defer a.Hints.mu.Unlock()
	delete(a.Hints.byRun, run)
}

func (a *LocalAdmission) hintJobs(run string, hints runHints) {
	if a == nil || a.Hints == nil {
		return
	}
	a.Hints.mu.Lock()
	defer a.Hints.mu.Unlock()
	if a.Hints.byRun == nil {
		a.Hints.byRun = make(map[string]runHints)
	}
	a.Hints.byRun[run] = hints
}

type jobHint struct {
	rank    int64
	history runstate.JobHistory
}

func (a *LocalAdmission) jobHint(ref runspec.NodeRef) (hint jobHint, hosted bool) {
	if a.Hints == nil {
		return jobHint{}, false
	}
	a.Hints.mu.Lock()
	defer a.Hints.mu.Unlock()
	run, hosted := a.Hints.byRun[string(ref.RunID)]
	return jobHint{run.ranks[string(ref.NodeID)], run.history[string(ref.NodeID)]}, hosted
}

func (a *LocalAdmission) node(ctx context.Context, accepted AcceptedRun, row runstate.NodeRow, body func(context.Context) error) error {
	hint, _ := a.jobHint(row.Ref)
	return a.machine(ctx, accepted, row, jobHint{rank: hint.rank}, false, body)
}

func (a *LocalAdmission) machine(ctx context.Context, accepted AcceptedRun, row runstate.NodeRow, hint jobHint, nonblocking bool, body func(context.Context) error) error {
	spec, err := admissionSpec(accepted)
	if err != nil {
		return err
	}
	if row.Ref.RunID != runspec.RunID(accepted.RunID) || row.Ref.NodeID == "" {
		return errors.New("claimed job admission requires its accepted run and job")
	}
	options := spec.Resolved.Settings.Options
	request := wingwire.AdmissionRequest{
		RunID:        wingwire.NodeHostParticipant(a.holderRunID(accepted.RunID), string(row.Ref.NodeID)),
		DisplayRunID: accepted.RunID + "/" + string(row.Ref.NodeID), Pipeline: spec.Request.Request.Pipeline,
		Priority: options.Priority.Value, Class: options.AdmissionClass.Value, NonBlocking: nonblocking,
		Resources:     jobResources(row.Execution),
		ExpectedP99MS: hint.history.P99MS, SampleCount: hint.history.Samples,
		Rank: hint.rank,
		// safety: job processes descend from this host process, so the daemon counts their CPU as this
		// lease's load up to its charge; without a pid every job's CPU reads as external load.
		PID: os.Getpid(),
	}
	return a.hold(ctx, row.Ref, request, func(ctx context.Context, _ Lease) error { return body(ctx) })
}

func jobResources(execution runspec.JobExecutionSettings) wingwire.HostResources {
	resources := wingwire.HostResources{Cores: execution.Cores, MemoryBytes: execution.MemoryBytes}
	// safety: the daemon applies its default core only to a request that names nothing.
	if resources.Cores == 0 && resources.MemoryBytes > 0 {
		resources.Cores = admission.DefaultChargeCores
	}
	return resources
}

func admissionSpec(accepted AcceptedRun) (runspec.Spec, error) {
	var spec runspec.Spec
	if accepted.RunID == "" || accepted.SpecHash == "" || accepted.PlanHash == "" || json.Unmarshal(accepted.Spec, &spec) != nil || string(spec.Hash) != accepted.SpecHash || string(spec.PlanHash) != accepted.PlanHash {
		return spec, errors.New("local admission requires the accepted run seal")
	}
	return spec, nil
}

func (a *LocalAdmission) holderRunID(run string) string {
	if a.Controller == "" {
		return run
	}
	return string(wingwire.RemoteRunID(a.Controller, run))
}

func (a *LocalAdmission) hold(parent context.Context, ref runspec.NodeRef, request wingwire.AdmissionRequest, body func(context.Context, Lease) error) (err error) {
	if err := context.Cause(parent); err != nil {
		return err
	}
	if a.Daemon == nil {
		return errors.New("local admission requires the controller admission client")
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	held, err := a.Daemon.Acquire(ctx, request, func(queued wingwire.Queued) {
		if a.Queued != nil {
			a.Queued(ctx, ref, queued)
		}
	})
	if held == nil {
		if err == nil {
			err = errors.New("local admission returned no lease")
		}
		if request.NonBlocking {
			var refused *wingdclient.AdmissionError
			if errors.As(err, &refused) && refused.Key == "capacity" {
				return errComputeBusy
			}
		}
		return localAdmissionFailure(errors.Join(context.Cause(ctx), err))
	}
	joined := make(chan error, 1)
	go func() {
		err := held.Watch(func(stopped wingwire.Cancel) {
			cancel(&lease.CancelError{Reason: stopped.Reason})
		})
		if err != nil {
			if errors.Is(err, wingdclient.ErrReattachRejected) {
				cancel(&admissionFailure{Outcome: runstate.NodeSuperseded, Err: &lease.CancelError{Reason: "local admission lease lost"}})
			} else {
				cancel(err)
			}
		}
		joined <- err
	}()
	defer func() {
		releaseErr := held.Release()
		watchErr := <-joined
		err = errors.Join(err, localAdmissionFailure(context.Cause(ctx)), releaseErr, watchErr)
	}()
	if err == nil && context.Cause(ctx) == nil {
		if tracker, ok := held.(admissionProcessTracker); ok {
			ctx = context.WithValue(ctx, admissionProcessObserverKey{}, tracker)
		}
		err = body(ctx, held)
	}
	return err
}

type admissionProcessObserverKey struct{}

type admissionProcessTracker interface {
	TrackProcess(ctx context.Context, pid int) error
	TrackCommand(ctx context.Context, pid int, birth string, finished bool) error
}

func observeAdmissionProcess(ctx context.Context, pid int) error {
	if tracker, ok := ctx.Value(admissionProcessObserverKey{}).(admissionProcessTracker); ok {
		return tracker.TrackProcess(ctx, pid)
	}
	return nil
}

func commandMeasurement(ctx context.Context) func(context.Context, int, string, bool) error {
	if tracker, ok := ctx.Value(admissionProcessObserverKey{}).(admissionProcessTracker); ok {
		return tracker.TrackCommand
	}
	return nil
}

func localAdmissionFailure(err error) error {
	if errors.Is(err, context.Canceled) && waitFailure(err, context.Canceled) == nil {
		return &admissionFailure{Outcome: runstate.NodeCancelled, Reason: string(hosterr.ReasonCancelled), Err: err}
	}
	var refused *wingdclient.AdmissionError
	if errors.As(err, &refused) && refused.Policy == wingwire.PolicyFail {
		return errors.Join(&admissionFailure{Outcome: runstate.NodeFailed, Err: err}, waitFailure(err, refused))
	}
	return err
}
