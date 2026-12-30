package wingd

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestAQueueChangeAnswersOnlyTheJobsItDecides(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		holder := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "holder", 2)))
		waiting := make([]AdmissionHTTPState, 20)
		for i := range waiting {
			waiting[i] = admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, fmt.Sprintf("job-%02d", i), 2)))
		}
		checks, birth := 0, d.birthReader()
		d.processBirth = func(pid int) (string, error) { checks++; return birth(pid) }
		answered := make(chan AdmissionHTTPState, len(waiting)+1)
		watch := func(path string) {
			answered <- admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, path+"?wait=true", nil))
		}
		go watch("/requests/" + holder.ID + "/watch")
		for _, job := range waiting {
			go watch("/requests/" + job.ID)
		}
		synctest.Wait()

		late := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "late", 2)))
		admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+waiting[5].ID, nil))
		synctest.Wait()
		if got := len(answered); got != 1 {
			t.Fatalf("a job joining and a job leaving answered %d of 21 open requests, want only the one that left", got)
		}
		if got := <-answered; got.ID != waiting[5].ID || got.State != "released" {
			t.Fatalf("answered %s in state %q, want the released job", got.ID, got.State)
		}
		// perf: a reader that also swept would make every change cost the square of the queue.
		if checks != 2 {
			t.Errorf("two queue changes checked processes %d times, want once each", checks)
		}

		admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+holder.ID, nil))
		synctest.Wait()
		states := map[string]string{}
		for range len(answered) {
			got := <-answered
			states[got.ID] = got.State
		}
		if len(states) != 2 || states[waiting[0].ID] != "granted" || states[holder.ID] != "released" {
			t.Fatalf("the holder leaving answered %v, want it and the first waiting job", states)
		}
		// safety: the open requests end only with their poll, which also refreshes the position a job reports.
		for range len(waiting) - 2 {
			if got := <-answered; got.State != "queued" || got.Queued.QueueLength != len(waiting)-1 {
				t.Errorf("job %s ended its poll as %q with %+v", got.ID, got.State, got.Queued)
			}
		}
		if late.State != "queued" {
			t.Errorf("late job is %q", late.State)
		}
	})
}

func TestAWaitingJobIsAnsweredAtOnceAfterAFailedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		persistence := &admissionMemoryStore{}
		d := newHTTPAdmissionTest(t, persistence)
		holder := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "holder", 2)))
		waiter := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "waiter", 2)))
		answered := make(chan AdmissionHTTPState, 1)
		go func() {
			answered <- admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, "/requests/"+waiter.ID+"?wait=true", nil))
		}()
		synctest.Wait()

		persistence.fail = true
		if got := admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+holder.ID, nil); got.Code == http.StatusOK {
			t.Fatal("a release that was not saved answered 200")
		}
		persistence.fail = false
		synctest.Wait()
		if len(answered) != 0 {
			t.Fatal("a release that was rolled back answered the waiting job")
		}

		start := time.Now()
		admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+holder.ID, nil))
		if got := <-answered; got.State != "granted" || time.Since(start) != 0 {
			t.Fatalf("the waiting job got %q after %v, want granted at once", got.State, time.Since(start))
		}
	})
}

func TestADeadHolderIsNoticedWithinASecondOnAnIdleQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		holder := admissionTestInput(t, "holder", 2)
		holder.RootPID, holder.Request.PID = os.Getppid(), os.Getppid()
		var err error
		if holder.ProcessBirth, err = procgroup.ProcessBirth(holder.RootPID); err != nil {
			t.Fatal(err)
		}
		admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", holder))
		var dead atomic.Bool
		birth := d.birthReader()
		d.processBirth = func(pid int) (string, error) {
			if dead.Load() && pid == holder.RootPID {
				return "", procgroup.ErrProcessAbsent
			}
			return birth(pid)
		}
		waiter := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "waiter", 2)))
		answered := make(chan AdmissionHTTPState, 1)
		go func() {
			answered <- admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, "/requests/"+waiter.ID+"?wait=true", nil))
		}()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go d.admissionLivenessLoop(ctx)
		synctest.Wait()

		dead.Store(true)
		start := time.Now()
		if got := <-answered; got.State != "granted" || time.Since(start) > time.Second {
			t.Fatalf("the waiting job got %q after %v, want granted within a second", got.State, time.Since(start))
		}
	})
}
