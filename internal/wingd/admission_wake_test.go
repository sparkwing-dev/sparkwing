package wingd

import (
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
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
