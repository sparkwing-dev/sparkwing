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
