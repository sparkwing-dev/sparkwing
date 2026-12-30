package wingd

import (
	"context"
	"net"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// NewUnconnectedRuntime builds a runtime whose listeners accept nothing, so a test can run it on a fake clock.
func NewUnconnectedRuntime(home string, open func(context.Context, string) (LocalController, error)) (LocalRuntime, error) {
	runtime, err := NewLocalRuntime(LocalRuntimeConfig{Admission: Config{Home: home, Sampler: runtimeSampler{}}, Dashboard: DashboardSettings{Address: "127.0.0.1:0"}, Open: open})
	if err != nil {
		return nil, err
	}
	runtime.(*localRuntime).listen = func(string, string) (net.Listener, error) {
		return &runtimeListener{closed: make(chan struct{})}, nil
	}
	return runtime, nil
}

// AdmissionWatchGrace lets process tests move a controller's clock past the grace.
const AdmissionWatchGrace = admissionWatchGrace

// FuncRunStore supplies scripted run state to admission tests.
type FuncRunStore struct {
	IsTerminal        func(runID string) (bool, error)
	Finalize          func(runID string)
	FinalizeCancelled func(runIDs []string, reason string) error
	NotReady          error
}

func (f *FuncRunStore) IsRunTerminal(runID wingwire.RunID) (bool, error) {
	if f == nil || f.IsTerminal == nil {
		return false, nil
	}
	return f.IsTerminal(string(runID))
}

func (f *FuncRunStore) FinalizeRun(runID string) {
	if f == nil || f.Finalize == nil {
		return
	}
	f.Finalize(runID)
}

func (f *FuncRunStore) FinalizeCancelledRuns(runIDs []string, reason string) error {
	if f == nil {
		return nil
	}
	if f.FinalizeCancelled != nil {
		return f.FinalizeCancelled(runIDs, reason)
	}
	for _, runID := range runIDs {
		f.FinalizeRun(runID)
	}
	return nil
}

func (f *FuncRunStore) Ready() error {
	if f == nil {
		return nil
	}
	return f.NotReady
}
