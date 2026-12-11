package nodehost

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

type dispatchMissStore struct {
	OwnerStore
	row      runstate.NodeRow
	attempts atomic.Int64
}

func (s *dispatchMissStore) ReconcileNode(context.Context, store.ReconcileRequest) (runstate.ReconciledNode, error) {
	s.attempts.Add(1)
	return runstate.ReconciledNode{Kind: runstate.Dispatch, Node: s.row}, nil
}

func TestLocalDispatchMissKeepsTheSnapshotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, host, input := newOwnerFixture(t, true)
		now := time.Now()
		row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Spec: []byte(`{"id":"job"}`), Status: runstate.StatusPending, ReadyAt: &now, StateSeq: 1}
		f.snapshot.Nodes = []runstate.NodeRow{row}
		storeWithMiss := &dispatchMissStore{OwnerStore: f, row: row}
		host.Store = storeWithMiss
		host.Local = func(runstate.NodeRow) bool { return true }
		host.Executor = ownerNodeFunc(func(context.Context, NodeInput) error { return errors.New("execution without award") })
		host.Decide = func(store.ScheduleSnapshot) store.ScheduleDecision { return store.ScheduleDecision{} }
		var holds atomic.Int64
		host.Wait = func(ctx context.Context, _ store.RunSnapshot) error {
			holds.Add(1)
			<-ctx.Done()
			return context.Cause(ctx)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := host.Run(ctx, input); done <- err }()
		time.Sleep(5*time.Second + time.Millisecond)
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if reads, claims := holds.Load(), storeWithMiss.attempts.Load(); reads != 1 || claims < 2 || claims > 4 {
			t.Fatalf("in five seconds: %d snapshot holds, %d dispatch attempts", reads, claims)
		}
	})
}
