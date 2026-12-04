package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

type outcomeWatch struct {
	run <-chan struct{}
}

func (w outcomeWatch) WatchRun(_ store.Team, _ string) store.RunWatch {
	return store.RunWatch{Run: w.run}
}

const outcomeFixtureRun = "run-fixture"

func heldOutcomeFixture(t *testing.T) (*Server, *store.Store, capability.Subject) {
	t.Helper()
	st := openEngineSQLite(t)
	var run store.Run
	run.ID, run.Pipeline, run.Status = outcomeFixtureRun, "fixture", "running"
	if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, run); err != nil {
		t.Fatal(err)
	}
	peer := capability.Subject{Kind: capability.SubjectLocal, ID: "local:fixture"}
	s := New(st, nil).WithPeerIdentity(func(*http.Request) capability.Subject { return peer })
	return s, st, peer
}

func beginHeldOutcome(t *testing.T, s *Server) <-chan *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/runs/"+outcomeFixtureRun+"?projection=outcome", nil)
	req.Header.Set("If-None-Match", `W/"running"`)
	req.Header.Set(localhostwire.SnapshotWaitHeader, "5000")
	handler := s.Handler()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		answered <- reply
	}()
	synctest.Wait()
	select {
	case reply := <-answered:
		t.Fatalf("controller answered without waiting: %d %s", reply.Code, reply.Body)
	default:
	}
	return answered
}

func TestHeldLocalRunOutcomeReturnsCancelledOnWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, st, _ := heldOutcomeFixture(t)
		wake := make(chan struct{})
		s.runWake = outcomeWatch{run: wake}
		answered := beginHeldOutcome(t, s)
		start := time.Now()
		if err := teststore.SeedRunFinish(st, t.Context(), store.DefaultTeam, outcomeFixtureRun, "cancelled", ""); err != nil {
			t.Fatal(err)
		}
		close(wake)
		reply := <-answered
		if reply.Code != http.StatusOK || reply.Header().Get("ETag") != `W/"cancelled"` || time.Since(start) >= 5*time.Second {
			t.Fatalf("held outcome = %d %s, waited %v", reply.Code, reply.Body, time.Since(start))
		}
	})
}

func TestHeldLocalRunOutcomeRefusesRevokedPeerImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, st, peer := heldOutcomeFixture(t)
		ctx := t.Context()
		_, admin, err := teststore.ProvisionCredential(ctx, st, capability.ProvisionSpec{
			Kind: capability.ProvisionMember, Team: string(store.DefaultTeam),
			Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "revoker"},
			Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.TeamAdmin},
		})
		if err != nil {
			t.Fatal(err)
		}
		tenant, err := st.ForTeam(ctx, store.DefaultTeam)
		if err != nil {
			t.Fatal(err)
		}
		answered := beginHeldOutcome(t, s)
		auth, err := st.AsOperator().ReadAuthentication(ctx, capability.CredentialLookup{Class: capability.CredentialPeer, Peer: peer}, capability.RequestEvidence{})
		if err != nil || len(auth.Authorities) != 1 {
			t.Fatalf("resolve local peer: %v", err)
		}
		actor := runstate.Actor{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: admin.Prefix}}
		start := time.Now()
		if err := tenant.RevokeAuthority(ctx, actor, auth.Authorities[0].Principal.Authority); err != nil {
			t.Fatal(err)
		}
		reply := <-answered
		if reply.Code != http.StatusUnauthorized || time.Since(start) != 0 {
			t.Fatalf("revoked hold answered %d after %v: %s", reply.Code, time.Since(start), reply.Body)
		}
	})
}

func TestHeldLocalRunOutcomeAnswersImmediatelyOnShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := heldOutcomeFixture(t)
		answered := beginHeldOutcome(t, s)
		start := time.Now()
		s.snapshotHolds.close()
		reply := <-answered
		if reply.Code != http.StatusServiceUnavailable || time.Since(start) != 0 {
			t.Fatalf("shutdown answered %d after %v: %s", reply.Code, time.Since(start), reply.Body)
		}
	})
}
