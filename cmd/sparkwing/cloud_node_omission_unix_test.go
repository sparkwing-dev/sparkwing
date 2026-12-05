//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runners"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
)

type recordedNodeSnapshotRead struct {
	sentHeld    string
	gotOmitted  string
	gotGen      string
	cacheCtrl   string
	status      int
	specPresent bool
	planPresent bool
}

// perf: a real hosted job claimed via the launcher and exchanged into NativeHosting runs to
// completion with every node snapshot omitting Spec and Plan and without extra startup reads.
func TestCloudHostedJobUsesHeldAcceptedOmission(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: compiles and executes a real Cloud SDK job end to end")
	}
	f := cloudDispatchTrigger(t)
	created, err := f.member.CreateRun(t.Context(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	cloud := newCloudDispatchLauncher(t, f)

	var mu sync.Mutex
	var nodeSnaps []recordedNodeSnapshotRead
	var exchangeGen string
	var launcherSawOmissionHeader bool

	inspect := func(base http.RoundTripper) http.RoundTripper {
		if base == nil {
			base = http.DefaultTransport
		}
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(r)
			if err != nil {
				return nil, err
			}
			path := r.URL.Path
			switch {
			case path == "/api/v1/launcher/claim" || path == "/api/v1/launcher/sync":
				if resp.Header.Get(localhostwire.AcceptedGenerationHeader) != "" || resp.Header.Get(localhostwire.AcceptedOmittedHeader) != "" {
					mu.Lock()
					launcherSawOmissionHeader = true
					mu.Unlock()
				}
			case path == "/api/v1/claims/exchange":
				if gen := resp.Header.Get(localhostwire.AcceptedGenerationHeader); gen != "" {
					mu.Lock()
					exchangeGen = gen
					mu.Unlock()
				}
			case strings.Contains(path, "/local-host/nodes/") && strings.HasSuffix(path, "/snapshot"):
				body, readErr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if readErr != nil {
					return nil, readErr
				}
				resp.Body = io.NopCloser(bytes.NewReader(body))
				var decoded localhostwire.LocalNodeSnapshot
				_ = json.Unmarshal(body, &decoded)
				rec := recordedNodeSnapshotRead{
					sentHeld:    r.Header.Get(localhostwire.AcceptedHeldHeader),
					gotOmitted:  resp.Header.Get(localhostwire.AcceptedOmittedHeader),
					gotGen:      resp.Header.Get(localhostwire.AcceptedGenerationHeader),
					cacheCtrl:   resp.Header.Get("Cache-Control"),
					status:      resp.StatusCode,
					specPresent: decoded.Run.Spec != nil,
					planPresent: len(decoded.Run.Plan) > 0 && string(decoded.Run.Plan) != "null",
				}
				mu.Lock()
				nodeSnaps = append(nodeSnaps, rec)
				mu.Unlock()
			}
			return resp, nil
		})
	}

	home := t.TempDir()
	httpClient := &http.Client{Transport: inspect(http.DefaultTransport)}
	host := runners.NativeHosting(runners.NativeHostingConfig{
		Home:         home,
		Controller:   client.EngineOptions{URL: f.endpoint, HTTP: httpClient},
		SubmitAccept: procenv.SubmitAcceptAll(),
		Source: func(_ context.Context, unit controllerwire.ClaimedUnit, connection client.EngineOptions) (source.Options, error) {
			return localAwardSourceOptions(home, unit, connection)
		},
	})

	planUnit := cloud.launch(t, capability.UnitPlan, "")
	if err := host.Host(t.Context(), planUnit); err != nil {
		t.Fatalf("plan pod execution failed: %v", err)
	}
	cloud.finish(t)

	nodeUnit := cloud.launch(t, capability.UnitNode, "verify")
	if nodeUnit.Accepted == nil || nodeUnit.Accepted.AcceptedGeneration <= 0 {
		t.Fatalf("node exchange did not capture AcceptedGeneration: %+v", nodeUnit.Accepted)
	}
	if err := host.Host(t.Context(), nodeUnit); err != nil {
		t.Fatalf("node pod execution failed: %v", err)
	}
	cloud.finish(t)

	detail, err := f.member.ReadRun(t.Context(), created.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != string(runstate.RunSuccess) {
		t.Fatalf("run status = %q, want %q", detail.Status, runstate.RunSuccess)
	}

	mu.Lock()
	defer mu.Unlock()
	if launcherSawOmissionHeader {
		t.Fatal("launcher claim or sync response carried omission headers")
	}
	_ = exchangeGen
	if len(nodeSnaps) == 0 {
		t.Fatal("expected node snapshot reads during hosted job execution")
	}
	if len(nodeSnaps) > 4 {
		t.Fatalf("expected at most 4 node snapshot reads during startup, got %d: %+v", len(nodeSnaps), nodeSnaps)
	}
	for i, s := range nodeSnaps {
		if s.status != http.StatusOK {
			t.Fatalf("node snapshot #%d status=%d", i+1, s.status)
		}
		if s.sentHeld == "" || s.gotOmitted != s.sentHeld {
			t.Fatalf("node snapshot #%d was not omitted: sent=%q omitted=%q", i+1, s.sentHeld, s.gotOmitted)
		}
		if s.specPresent || s.planPresent {
			t.Fatalf("node snapshot #%d carried spec=%v plan=%v on wire", i+1, s.specPresent, s.planPresent)
		}
		if s.cacheCtrl != "no-store" {
			t.Fatalf("node snapshot #%d Cache-Control=%q, want no-store", i+1, s.cacheCtrl)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
