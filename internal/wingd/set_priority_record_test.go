package wingd_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/journal"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type refusableAdmissionStore struct {
	*store.Store
	refuse atomic.Bool
}

func (s *refusableAdmissionStore) SaveMachineAdmissionWithArrivals(ctx context.Context, data []byte, arrivals map[string]uint64) error {
	if s.refuse.Load() {
		return errors.New("save refused")
	}
	return s.Store.SaveMachineAdmissionWithArrivals(ctx, data, arrivals)
}

func TestSetPriority_RecordsEachAppliedChange(t *testing.T) {
	cases := []struct {
		name       string
		run, mode  string
		priority   int
		requests   int
		refuseSave bool
		wantErr    bool
		want       []float64
	}{
		{name: "absolute priority", run: "mover", priority: 7, requests: 1, want: []float64{7}},
		{name: "relative mode records the resolved priority", run: "mover", mode: "front", requests: 1, want: []float64{5}},
		{name: "a repeated request is recorded again", run: "mover", priority: 7, requests: 2, want: []float64{7, 7}},
		{name: "unknown run", run: "absent", priority: 7, requests: 1},
		{name: "unknown mode", run: "mover", mode: "sideways", requests: 1, wantErr: true},
		{name: "change that was not saved", run: "mover", priority: 7, requests: 1, refuseSave: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := shortHome(t)
			state, err := store.Open(t.Context(), filepath.Join(home, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := state.Close(); err != nil {
					t.Error(err)
				}
			})
			admissions := &refusableAdmissionStore{Store: state}
			td := startDaemon(t, wingd.Config{Home: home, AdmissionStore: admissions, Sampler: newFakeSampler(4, 8<<30)})
			mustAcquire(t, ensure(t, home, ""), coreReq("hog", 4))
			for _, waiter := range []struct {
				run      string
				priority int
			}{{"high", 4}, {"mover", 0}} {
				request := coreReq(waiter.run, 1)
				request.Priority = waiter.priority
				positions, _ := acquireAsync(t, ensure(t, home, ""), request)
				waitForQueue(t, positions)
			}
			client := ensure(t, home, "")

			admissions.refuse.Store(tc.refuseSave)
			for range tc.requests {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				_, err := client.SetPriority(ctx, tc.run, tc.priority, tc.mode)
				cancel()
				if (err != nil) != tc.wantErr {
					t.Fatalf("set priority error = %v, want error %v", err, tc.wantErr)
				}
			}
			admissions.refuse.Store(false)

			if got := reprioritizedCount(queueOnce(t, home)); got != len(tc.want) {
				t.Errorf("events window counts %d reprioritized, want %d", got, len(tc.want))
			}
			td.stopAndWait(t)
			var recorded []float64
			for _, record := range journalRecords(t, home) {
				if record.Kind != "reprioritize" {
					continue
				}
				priority, ok := record.Data["priority"].(float64)
				if record.RunID != tc.run || !ok {
					t.Fatalf("record = %+v, want run %q with a priority", record, tc.run)
				}
				recorded = append(recorded, priority)
			}
			if !slices.Equal(recorded, tc.want) {
				t.Errorf("journal priorities = %v, want %v", recorded, tc.want)
			}
		})
	}
}

func TestSetPriority_RecordsTheChangeBeforeTheGrantItCauses(t *testing.T) {
	home := shortHome(t)
	td := startDaemon(t, wingd.Config{Home: home, Sampler: newFakeSampler(4, 8<<30)})
	mustAcquire(t, ensure(t, home, ""), coreReq("hog", 2))
	blocked, _ := acquireAsync(t, ensure(t, home, ""), coreReq("blocked", 3))
	waitForQueue(t, blocked)
	positions, granted := acquireAsync(t, ensure(t, home, ""), coreReq("mover", 1))
	waitForQueue(t, positions)

	setPriority(t, home, "mover", 7, "")
	if got := waitResult(t, granted, 5*time.Second); got.err != nil {
		t.Fatalf("the raised run was not admitted: %v", got.err)
	}
	td.stopAndWait(t)

	var kinds []string
	for _, record := range journalRecords(t, home) {
		if record.RunID == "mover" && (record.Kind == "reprioritize" || record.Kind == "grant") {
			kinds = append(kinds, record.Kind)
		}
	}
	if want := []string{"reprioritize", "grant"}; !slices.Equal(kinds, want) {
		t.Fatalf("journal order = %v, want %v", kinds, want)
	}
}

func journalRecords(t *testing.T, home string) []journal.Record {
	t.Helper()
	dir, err := wingd.StateDir(home)
	if err != nil {
		t.Fatal(err)
	}
	records, _, err := journal.ReadWithStats(dir)
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func reprioritizedCount(state wingwire.QueueState) int {
	if state.Events == nil {
		return 0
	}
	return state.Events.Reprioritized
}
