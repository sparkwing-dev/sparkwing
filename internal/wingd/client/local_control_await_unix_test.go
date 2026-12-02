//go:build unix

package client

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestAwaitLocalControllerGivesUpOnAHungStartWithinThePredecessorWait(t *testing.T) {
	home := shortHome(t)
	synctest.Test(t, func(t *testing.T) {
		lock, err := wingd.AcquireControllerLock(home)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Close() }()
		budget := Options{}.predecessorWaitTimeout()
		ctx, cancel := context.WithTimeout(t.Context(), 10*budget)
		defer cancel()
		start := time.Now()
		_, err = AwaitLocalController(ctx, home)
		var failure *apierr.Error
		if !errors.As(err, &failure) || !strings.Contains(failure.Message, "a controller start for home "+home+" is in progress but did not answer within "+budget.String()) {
			t.Fatalf("a hung start = %v; want a bounded refusal", err)
		}
		if waited := time.Since(start); waited < budget || waited > budget+electionPaceMax {
			t.Fatalf("waited %s for a hung start; want about %s", waited, budget)
		}
	})
}

func TestAwaitLocalControllerRefusesAStoppingControllerAtOnce(t *testing.T) {
	home := shortHome(t)
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != controllerPath+"status" {
			http.NotFound(w, r)
			return
		}
		writeHTTPFixture(w, wingd.LocalStatus{Stopping: true, PID: 7, Version: "test"})
	}))
	_, err := AwaitLocalController(t.Context(), home)
	var failure *apierr.Error
	if !errors.As(err, &failure) || failure.Message != "the local controller for home "+home+" is stopping" || !strings.Contains(failure.Hint, "sparkwing daemon status") {
		t.Fatalf("a stopping controller = %v; want an immediate stopping refusal", err)
	}
}
