package wingd

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
)

var gzipMagic = []byte{0x1f, 0x8b}

func profileRequest(t *testing.T, ctx context.Context, query string, socket bool, peer localhostwire.LocalPeerIdentity) *httptest.ResponseRecorder {
	t.Helper()
	ctx = localhostwire.WithLocalPeer(ctx, peer)
	if socket {
		ctx = context.WithValue(ctx, socketPeerContextKey{}, true)
	}
	d, err := New(Config{Home: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, controllerHTTPPath+"profile?"+query, nil))
	return recorder
}

func ownerPeer(t *testing.T) localhostwire.LocalPeerIdentity {
	t.Helper()
	peer, err := controllerPeerIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return peer
}

func TestDaemonProfileServesOnlyTheControllerAccount(t *testing.T) {
	owner := ownerPeer(t)
	if got := profileRequest(t, t.Context(), "type=heap", true, owner); got.Code != http.StatusOK || !bytes.HasPrefix(got.Body.Bytes(), gzipMagic) {
		t.Fatalf("owner heap profile: HTTP %d %q", got.Code, got.Body.Bytes()[:min(got.Body.Len(), 64)])
	}
	foreign := owner.Clone()
	switch runtime.GOOS {
	case "windows":
		foreign.SID += "-1"
	default:
		other := *owner.UID + 1
		foreign.UID = &other
	}
	if got := profileRequest(t, t.Context(), "type=heap", true, foreign); got.Code != http.StatusUnauthorized || bytes.HasPrefix(got.Body.Bytes(), gzipMagic) {
		t.Fatalf("foreign account: HTTP %d", got.Code)
	}
	if got := profileRequest(t, t.Context(), "type=heap", false, owner); got.Code != http.StatusUnauthorized || bytes.HasPrefix(got.Body.Bytes(), gzipMagic) {
		t.Fatalf("unverified transport: HTTP %d", got.Code)
	}
}

func TestDaemonProfileIsServedOnTheAPISocketAndNotTheDashboard(t *testing.T) {
	f := &runtimeControllerFixture{}
	r := newRuntimeFixture(t, f)
	r.listen = nil
	lifecycle := NewLocalLifecycle(r, nil)
	status, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lifecycle.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	socketPath, err := APISocketPath(f.home)
	if err != nil {
		t.Fatal(err)
	}
	socket := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return DialSocket(ctx, socketPath, 5*time.Second)
	}}}
	t.Cleanup(socket.CloseIdleConnections)
	read := func(client *http.Client, base string) (int, []byte) {
		response, err := client.Get(base + controllerHTTPPath + "profile?type=heap")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, body
	}
	if code, body := read(socket, "http://sparkwing-api"); code != http.StatusOK || !bytes.HasPrefix(body, gzipMagic) {
		t.Fatalf("API socket profile: HTTP %d", code)
	}
	if status.DashboardURL == "" {
		t.Fatal("dashboard is not serving")
	}
	browser := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	if code, body := read(browser, status.DashboardURL); code == http.StatusOK || bytes.HasPrefix(body, gzipMagic) {
		t.Fatalf("dashboard listener served a profile: HTTP %d", code)
	}
}

func TestDaemonProfileRefusesAConcurrentCapture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		first := make(chan int, 1)
		go func() { first <- serveProfileRequest(ctx, "type=mutex&seconds=30").Code }()
		synctest.Wait()
		for _, query := range []string{"type=heap", "type=cpu&seconds=1", "type=mutex&seconds=1"} {
			got := serveProfileRequest(t.Context(), query)
			if got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "another profile capture is running") {
				t.Fatalf("concurrent %s: HTTP %d %s", query, got.Code, got.Body.String())
			}
		}
		cancel()
		if code := <-first; code == http.StatusOK {
			t.Fatal("cancelled capture returned a profile")
		}
		if got := serveProfileRequest(t.Context(), "type=heap"); got.Code != http.StatusOK {
			t.Fatalf("capture after a cancelled one: HTTP %d %s", got.Code, got.Body.String())
		}
	})
}

func TestDaemonProfileCancelledCPUCaptureStopsTheProfiler(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if got := serveProfileRequest(cancelled, "type=cpu&seconds=30"); got.Code == http.StatusOK {
		t.Fatal("cancelled CPU capture returned a profile")
	}
	if err := pprof.StartCPUProfile(io.Discard); err != nil {
		t.Fatalf("cancelled capture left the CPU profiler running: %v", err)
	}
	pprof.StopCPUProfile()
}

type blockedProfileWriter struct {
	*httptest.ResponseRecorder
	writing, release chan struct{}
}

func (w blockedProfileWriter) Write(data []byte) (int, error) {
	close(w.writing)
	<-w.release
	return w.ResponseRecorder.Write(data)
}

func TestDaemonProfileReleasesTheCaptureBeforeWritingTheResponse(t *testing.T) {
	stalled := blockedProfileWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveProfile(stalled, httptest.NewRequestWithContext(t.Context(), http.MethodGet, controllerHTTPPath+"profile?type=heap", nil))
	}()
	<-stalled.writing
	got := serveProfileRequest(t.Context(), "type=heap")
	close(stalled.release)
	<-done
	if got.Code != http.StatusOK {
		t.Fatalf("a stalled reader held the capture: HTTP %d %s", got.Code, got.Body.String())
	}
}

func TestDaemonProfileRefusesTheWindowsTransport(t *testing.T) {
	ctx := localhostwire.WithLocalPeer(t.Context(), localhostwire.LocalPeerIdentity{GOOS: "windows", SID: "S-1-5-21-1"})
	got := serveProfileRequest(ctx, "type=heap")
	if got.Code != http.StatusNotFound || !strings.Contains(got.Body.String(), "unsupported_route") || profileCapture.Load() {
		t.Fatalf("Windows transport: HTTP %d %s", got.Code, got.Body.String())
	}
}

func serveProfileRequest(ctx context.Context, query string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	serveProfile(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, controllerHTTPPath+"profile?"+query, nil))
	return recorder
}

func TestDaemonProfileCapsTheWindowOnTheServer(t *testing.T) {
	owner := ownerPeer(t)
	for _, query := range []string{
		"type=cpu&seconds=61",
		"type=cpu&seconds=3600",
		"type=mutex&seconds=0",
		"type=block&seconds=-1",
		"type=cpu",
		"type=cpu&seconds=1.5",
		"type=heap&seconds=5",
		"type=goroutine&seconds=",
	} {
		if got := profileRequest(t, t.Context(), query, true, owner); got.Code != http.StatusBadRequest {
			t.Fatalf("%s: HTTP %d: %s", query, got.Code, got.Body.String())
		}
	}
}

func TestDaemonProfileRejectsUnservedTypes(t *testing.T) {
	owner := ownerPeer(t)
	for _, kind := range []string{"", "cmdline", "trace", "threadcreate", "symbol", "profile", "CPU"} {
		if got := profileRequest(t, t.Context(), "type="+kind, true, owner); got.Code != http.StatusBadRequest {
			t.Fatalf("type %q: HTTP %d", kind, got.Code)
		}
	}
	got := profileRequest(t, t.Context(), "type=goroutine&debug=2", true, owner)
	if got.Code != http.StatusOK || !bytes.HasPrefix(got.Body.Bytes(), gzipMagic) {
		t.Fatalf("goroutine profile is not the aggregated protobuf form: HTTP %d %q", got.Code, got.Body.Bytes()[:min(got.Body.Len(), 120)])
	}
}

func TestDaemonProfileSamplesContentionOnlyDuringTheWindow(t *testing.T) {
	var blockRate atomic.Int64
	restore := setBlockProfileRate
	setBlockProfileRate = func(rate int) { blockRate.Store(int64(rate)); restore(rate) }
	t.Cleanup(func() { setBlockProfileRate = restore })
	mutexBefore := runtime.SetMutexProfileFraction(-1)
	sampling := map[string]func() bool{
		"mutex": func() bool { return runtime.SetMutexProfileFraction(-1) == profileMutexFraction },
		"block": func() bool { return blockRate.Load() == profileBlockRateNanos },
	}
	for kind, on := range sampling {
		for _, cancelled := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan int, 1)
				go func() { done <- serveProfileRequest(ctx, "type="+kind+"&seconds=30").Code }()
				synctest.Wait()
				if !on() {
					t.Fatalf("%s sampling is off during the capture window", kind)
				}
				if cancelled {
					cancel()
				}
				code := <-done
				if (code == http.StatusOK) == cancelled {
					t.Fatalf("%s capture (cancelled=%t): HTTP %d", kind, cancelled, code)
				}
				if on() || runtime.SetMutexProfileFraction(-1) != mutexBefore || blockRate.Load() != 0 {
					t.Fatalf("%s sampling stayed on after the capture (cancelled=%t)", kind, cancelled)
				}
			})
		}
	}
}
