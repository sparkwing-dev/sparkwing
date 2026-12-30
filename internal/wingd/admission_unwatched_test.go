package wingd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

// The holder in these tests is the test process, which stays alive as a runner does between jobs.
func TestUnwatchedAdmissionReturnsItsCapacity(t *testing.T) {
	for _, test := range []struct {
		name            string
		watched, queued bool
		freed           bool
	}{{"unwatched holder", false, false, true}, {"unwatched waiter", false, true, true}, {"watched holder", true, false, false}} {
		t.Run(test.name, func(t *testing.T) {
			now := time.Now()
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			d.cfg.Now = func() time.Time { return now }
			first := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "first", 2)))
			second := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "second", 2)))
			lost, watched := first, second
			if test.queued {
				lost, watched = second, first
			}
			for range 5 {
				now = now.Add(admissionPollDuration)
				admissionHTTPCall(t, d, http.MethodGet, "/requests/"+watched.ID, nil)
				if test.watched {
					admissionHTTPCall(t, d, http.MethodGet, "/requests/"+lost.ID, nil)
				}
				if err := d.reapAdmission(); err != nil {
					t.Fatal(err)
				}
			}
			if active := d.admissionTickets[lost.ID].Active; active == test.freed {
				t.Fatalf("after 100s the request is active=%t, want %t", active, !test.freed)
			}
			if !d.admissionTickets[watched.ID].Active {
				t.Fatal("a watched request lost its place")
			}
			if got := admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, "/requests/"+second.ID, nil)); !test.queued && (got.Grant != nil) != test.freed {
				t.Fatalf("the waiting job is granted=%t, want %t", got.Grant != nil, test.freed)
			}
		})
	}
}

func TestStalledControllerKeepsWatchedAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		d.cfg.Now = func() time.Time { return now }
		held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "held", 2)))
		admissionHTTPCall(t, d, http.MethodGet, "/requests/"+held.ID, nil)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			request := admissionHTTPRequest(t, ctx, http.MethodGet, "/requests/"+held.ID+"/watch?wait=true", nil)
			d.admissionHTTP(http.NotFoundHandler()).ServeHTTP(httptest.NewRecorder(), request)
		}()
		synctest.Wait()
		now = now.Add(time.Hour)
		if err := d.reapAdmission(); err != nil {
			t.Fatal(err)
		}
		if !d.admissionTickets[held.ID].Active {
			t.Error("a job being watched lost its capacity when the controller stalled")
		}
		cancel()
		<-done
		if err := d.reapAdmission(); err != nil {
			t.Fatal(err)
		}
		if !d.admissionTickets[held.ID].Active {
			t.Error("the grace did not restart when the watch ended")
		}
	})
}

func TestRestartGivesEveryAdmissionAFreshGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &admissionMemoryStore{}
		d := newHTTPAdmissionTest(t, store)
		lost := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "lost", 2)))
		next := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "next", 2)))
		pass := func(elapsed time.Duration) {
			t.Helper()
			time.Sleep(elapsed)
			admissionHTTPCall(t, d, http.MethodGet, "/requests/"+next.ID, nil)
			if err := d.reapAdmission(); err != nil {
				t.Fatal(err)
			}
		}
		pass(0)
		pass(admissionWatchGrace - time.Second)

		d = newHTTPAdmissionTest(t, store)
		pass(0)
		pass(admissionWatchGrace - time.Second)
		if !d.admissionTickets[lost.ID].Active {
			t.Fatal("time from before the restart counted against a host that had no controller to ask")
		}
		pass(2 * time.Second)
		if d.admissionTickets[lost.ID].Active {
			t.Fatal("the restarted controller never took back an unwatched admission")
		}

		late := admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, "/requests/"+lost.ID, nil))
		if late.Cancel == nil || late.Grant != nil {
			t.Fatalf("a host that asks again after its capacity moved on got %+v, want a cancellation", late)
		}
		admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+lost.ID, nil)
		if got := admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, "/requests/"+next.ID, nil)); got.Grant == nil {
			t.Fatalf("the late host's release took the next job's capacity: %+v", got)
		}
	})
}

func TestAdmissionIsTakenBackAfterItsHostStopsWatching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "held", 2)))
		stopWatching := d.watchAdmission(d.admissionTickets[held.ID].Subject, held.ID)
		pass := func(elapsed time.Duration) bool {
			t.Helper()
			time.Sleep(elapsed)
			if err := d.reapAdmission(); err != nil {
				t.Fatal(err)
			}
			return d.admissionTickets[held.ID].Active
		}
		if !pass(time.Hour) {
			t.Fatal("a watched job lost its capacity")
		}
		d.watchAdmission("another host", held.ID)()
		stopWatching()
		if !pass(50 * time.Second) {
			t.Fatal("two missed polls cost a host its capacity")
		}
		d.watchAdmission("another host", held.ID)()
		if pass(11 * time.Second) {
			t.Fatal("the capacity of a finished job whose release was lost never came back")
		}
	})
}

func TestAdmissionGraceSurvivesARollback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &admissionMemoryStore{}
		d := newHTTPAdmissionTest(t, store)
		held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "held", 1)))
		stopWatching := d.watchAdmission(d.admissionTickets[held.ID].Subject, held.ID)
		before := d.admissionTickets[held.ID]
		store.fail = true
		admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "refused", 1))
		store.fail = false
		if d.admissionTickets[held.ID] == before {
			t.Fatal("the failed commit did not rebuild the tickets")
		}
		if err := d.reapAdmission(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(admissionPollDuration)
		stopWatching()
		time.Sleep(admissionWatchGrace - time.Second)
		if err := d.reapAdmission(); err != nil {
			t.Fatal(err)
		}
		if !d.admissionTickets[held.ID].Active {
			t.Fatal("a rollback during a request cost its host part of the grace")
		}
	})
}
