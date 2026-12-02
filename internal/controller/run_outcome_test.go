package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

type outcomeWatch struct {
	armed chan struct{}
	run   chan struct{}
}

func (w outcomeWatch) WatchRun(_ store.Team, _ string) store.RunWatch {
	w.armed <- struct{}{}
	return store.RunWatch{Run: w.run}
}

func TestHeldLocalRunOutcomeReturnsCancelledOnWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := openEngineSQLite(t)
		var run store.Run
		run.ID, run.Pipeline, run.Status = "run-fixture", "fixture", "running"
		if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, run); err != nil {
			t.Fatal(err)
		}
		s := New(st, nil).WithPeerIdentity(func(*http.Request) capability.Subject {
			return capability.Subject{Kind: capability.SubjectLocal, ID: "local:fixture"}
		})
		watch := outcomeWatch{armed: make(chan struct{}, 2), run: make(chan struct{})}
		s.runWake = watch
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/runs/run-fixture?projection=outcome", nil)
		req.Header.Set("If-None-Match", `W/"running"`)
		req.Header.Set(localhostwire.SnapshotWaitHeader, "5000")
		handler := s.Handler()
		start := time.Now()
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, req)
			answered <- reply
		}()
		select {
		case <-watch.armed:
		case <-answered:
			t.Fatal("controller answered without waiting")
		}
		synctest.Wait()
		if err := teststore.SeedRunFinish(st, t.Context(), store.DefaultTeam, run.ID, "cancelled", ""); err != nil {
			t.Fatal(err)
		}
		close(watch.run)
		reply := <-answered
		if reply.Code != http.StatusOK || reply.Header().Get("ETag") != `W/"cancelled"` || time.Since(start) >= 5*time.Second {
			t.Fatalf("held outcome = %d %s, waited %v", reply.Code, reply.Body, time.Since(start))
		}
	})
}
