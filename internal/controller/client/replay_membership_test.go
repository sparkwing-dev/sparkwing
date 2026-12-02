package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestJobBoundReplayMembershipNamesTheControllerUpgradeWhenTheRouteIsMissing(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		routepolicy.WriteRouteMiss(w, nil)
	}))
	defer server.Close()
	options := EngineOptions{URL: server.URL, HTTP: server.Client(), Bearer: func(context.Context) (string, error) { return "award", nil }}
	host, err := NewNodeHostClient(options, "run", "target")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	_, bound, err := host.ReadReplayMembership(t.Context())
	var refused *apierr.Error
	if !bound || !errors.As(err, &refused) || refused.Code != hosterr.VersionUnsupported || requests.Load() != 1 {
		t.Fatalf("old controller membership: bound=%v requests=%d error=%v", bound, requests.Load(), err)
	}
	owner, err := NewLocalHostClient(options, "run")
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, bound, err := owner.ReadReplayMembership(t.Context()); bound || err != nil || requests.Load() != 1 {
		t.Fatalf("run-wide host asked for membership: bound=%v requests=%d error=%v", bound, requests.Load(), err)
	}
}
