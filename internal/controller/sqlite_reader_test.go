package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestSQLiteNodeRequestReadsWhileWriterHoldsConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		held, release := make(chan struct{}), make(chan struct{})
		var holdWrite atomic.Bool
		clock := teststore.WithClock(func() time.Time {
			if holdWrite.Swap(false) {
				close(held)
				<-release
			}
			return now
		})
		server, _, tenant, owner, bearer := localHostAwardFixture(t, clock)
		acceptCapacityPlan(t, server, tenant, owner, "global", "queue", 1, 1, "build")
		handler := server.Handler()
		read := func() *httptest.ResponseRecorder {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/runs/1/local-host/nodes/build", nil)
			req.Header.Set("Authorization", "Bearer "+bearer)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			return resp
		}
		decode := func(resp *httptest.ResponseRecorder) runstate.NodeRow {
			t.Helper()
			var node runstate.NodeRow
			if resp.Code != http.StatusOK {
				t.Fatalf("node request returned %d: %s", resp.Code, resp.Body)
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &node); err != nil {
				t.Fatal(err)
			}
			return node
		}
		before := decode(read())
		ref := runspec.NodeRef{RunID: "run", NodeID: "build"}
		actor := engineActor(capability.Authorized{Principal: owner, Binding: owner.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run"}})
		written := make(chan error, 1)
		holdWrite.Store(true)
		go func() {
			_, err := tenant.TransitionNode(t.Context(), store.ReadyNode{Ref: ref, Actor: actor})
			written <- err
		}()
		<-held
		response := make(chan *httptest.ResponseRecorder, 1)
		go func() { response <- read() }()
		synctest.Wait()
		var during *httptest.ResponseRecorder
		select {
		case during = <-response:
		default:
			t.Error("node request waited for the store's writer connection")
		}
		close(release)
		if err := <-written; err != nil {
			t.Fatal(err)
		}
		if during != nil {
			node := decode(during)
			if node.Ref != ref || node.StateSeq != before.StateSeq {
				t.Fatalf("node during write = %s at sequence %d, want %s at %d", node.Ref, node.StateSeq, ref, before.StateSeq)
			}
		}
		if after := decode(read()); after.StateSeq != before.StateSeq+1 {
			t.Fatalf("node after commit has sequence %d, want %d", after.StateSeq, before.StateSeq+1)
		}
		engineSQL(t, server.store, `UPDATE capabilities SET revoked_at=?, authority_json=CAST(json_set(authority_json, '$.value.revoked_at', ?) AS BLOB) WHERE prefix=?`,
			now.UnixNano(), now.UTC().Format(time.RFC3339Nano), owner.Authority.ID)
		if resp := read(); resp.Code != http.StatusUnauthorized && resp.Code != http.StatusForbidden {
			t.Fatalf("node request after committed revocation returned %d: %s", resp.Code, resp.Body)
		}
	})
}
