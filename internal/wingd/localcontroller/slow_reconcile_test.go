//go:build unix

package localcontroller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
)

// The controller commits the owner's reconcile and answers only after the runner's fixed request timeout. The owner's
// call client waits for that answer instead of abandoning a claim the controller already made.
func TestOwnerReconcileCommittedAfterTheRunnerTimeoutReachesTheOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var answered atomic.Int32
		late := wingdclient.RequestTimeout + 15*time.Second
		award := openLocalAward(t, settlePlan(), func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/jobs/leaf/reconcile") {
					next.ServeHTTP(w, r)
					return
				}
				committed := httptest.NewRecorder()
				next.ServeHTTP(committed, r)
				time.Sleep(late)
				for key, values := range committed.Header() {
					w.Header()[key] = values
				}
				w.WriteHeader(committed.Code)
				_, _ = w.Write(committed.Body.Bytes())
				answered.Add(1)
			})
		})
		controller, err := client.NewEngineClient(award.options)
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		reconciled, err := (&nodehost.RemoteOwnerStore{Controller: controller}).ReconcileNode(t.Context(), store.ReconcileRequest{Ref: runspec.NodeRef{RunID: runspec.RunID(award.admitted.RunID), NodeID: "leaf"}, Actor: award.actor, Policy: runstate.SourceNone})
		if err != nil || answered.Load() != 1 || time.Since(started) < late {
			t.Fatalf("a reconcile answered after %s ended with %v after %s; want the committed answer", late, err, time.Since(started))
		}
		if reconciled.Node.Ref.NodeID != "leaf" || reconciled.Node.Generation == 0 {
			t.Fatalf("the owner received job %q at generation %d, want the leaf's committed reconciliation", reconciled.Node.Ref.NodeID, reconciled.Node.Generation)
		}
	})
}
