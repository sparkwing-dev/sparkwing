package nodehost

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func onEachStore(t *testing.T, check func(*testing.T, func(*testing.T, ...store.Option) *store.Store)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { check(t, openStore) })
	t.Run("postgres", func(t *testing.T) {
		check(t, func(t *testing.T, opts ...store.Option) *store.Store {
			return teststore.OpenPostgresSchema(t, append([]store.Option{withHostPolicies()}, opts...)...)
		})
	})
}

func (f waitFixture) recorded(t *testing.T, job string, kinds ...string) []store.StateEvent {
	t.Helper()
	events, err := f.Tenant.ReadStateEvents(t.Context(), f.Input.RunID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(events, func(e store.StateEvent) bool { return e.NodeID != job || !slices.Contains(kinds, e.Kind) })
}

func (f waitFixture) advance(d time.Duration) time.Time {
	*f.clock = f.clock.Add(d)
	return *f.clock
}

func TestALapsedClaimRecordsWhenItsRunnerWasLastHeard(t *testing.T) {
	onEachStore(t, func(t *testing.T, open func(*testing.T, ...store.Option) *store.Store) {
		for _, started := range []bool{false, true} {
			f := newWaitFixtureOn(t, open, 0, waitJob("job"))
			releaseRemote(t, f.storeHostFixture, "job")
			claimed := f.advance(time.Second)
			_, input := claimRemote(t, f.storeHostFixture, "job")
			if started {
				f.begin(t, &input)
			}
			f.advance(10 * time.Minute)
			f.lapse(t)
			if got := f.lastHeard(t); !got.Equal(claimed) {
				t.Fatalf("started=%t: last heard at %v, want the claim at %v", started, got, claimed)
			}

			releaseRemote(t, f.storeHostFixture, "job")
			f.advance(time.Minute)
			_, input = claimRemote(t, f.storeHostFixture, "job")
			if started {
				f.begin(t, &input)
			}
			renewed := f.advance(time.Minute)
			if _, err := f.Tenant.RenewNodeClaim(t.Context(), f.ref("job"), executorActor(input)); err != nil {
				t.Fatal(err)
			}
			f.advance(10 * time.Minute)
			f.lapse(t)
			if got := f.lastHeard(t); !got.Equal(renewed) {
				t.Fatalf("started=%t: renewed claim last heard at %v, want %v", started, got, renewed)
			}
			if !started {
				continue
			}
			releaseRemote(t, f.storeHostFixture, "job")
			last := f.advance(time.Minute)
			_, input = claimRemote(t, f.storeHostFixture, "job")
			f.begin(t, &input)
			f.advance(10 * time.Minute)
			f.lapse(t)
			if failed := f.recorded(t, "job", "job_failed"); len(failed) != 1 || !f.lastHeard(t).Equal(last) {
				t.Fatalf("the lapse that failed the job recorded %+v, want last heard at %v", failed, last)
			}
		}
	})
}

func TestACancelledJobRecordsWhenItsLostRunnerWasLastHeard(t *testing.T) {
	onEachStore(t, func(t *testing.T, open func(*testing.T, ...store.Option) *store.Store) {
		f := newWaitFixtureOn(t, open, 0, waitJob("job"))
		releaseRemote(t, f.storeHostFixture, "job")
		claimed := f.advance(time.Second)
		_, input := claimRemote(t, f.storeHostFixture, "job")
		f.begin(t, &input)
		if _, err := f.Tenant.TransitionNode(t.Context(), store.CancelNode{Ref: f.ref("job"), Actor: f.Input.Owner}); err != nil {
			t.Fatal(err)
		}
		f.advance(10 * time.Minute)
		f.lapse(t)
		if got := f.recorded(t, "job", "job_cancelled"); len(got) != 1 || !f.lastHeard(t).Equal(claimed) {
			t.Fatalf("the lapse that cancelled the job recorded %+v, want last heard at %v", got, claimed)
		}
	})
}

func (f waitFixture) lastHeard(t *testing.T) time.Time {
	t.Helper()
	events := f.recorded(t, "job", "job_requeued", "job_failed", "job_cancelled")
	if len(events) == 0 {
		t.Fatal("the lapse left no event")
	}
	var payload struct {
		Cause       string    `json:"cause"`
		LastHeardAt time.Time `json:"last_heard_at"`
	}
	if err := json.Unmarshal(events[len(events)-1].Payload, &payload); err != nil || payload.Cause != string(runstate.CauseLeaseLapse) {
		t.Fatalf("lapse payload = %s, %v", events[len(events)-1].Payload, err)
	}
	return payload.LastHeardAt
}

func TestAHandedBackJobRecordsWhyItsClaimEnded(t *testing.T) {
	onEachStore(t, func(t *testing.T, open func(*testing.T, ...store.Option) *store.Store) {
		f := newWaitFixtureOn(t, open, 0, waitJob("job"))
		releaseRemote(t, f.storeHostFixture, "job")
		_, input := claimRemote(t, f.storeHostFixture, "job")
		if err := f.Tenant.RelinquishStart(t.Context(), waitBinding(input), executorActor(input)); err != nil {
			t.Fatal(err)
		}
		got := f.recorded(t, "job", "job_requeued")
		if len(got) != 1 || string(got[0].Payload) != `{"cause":"release"}` {
			t.Fatalf("hand-back recorded as %+v", got)
		}
	})
}
