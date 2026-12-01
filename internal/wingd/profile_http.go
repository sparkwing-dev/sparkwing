package wingd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// DaemonProfileMaxSeconds caps a timed profile capture; the controller refuses longer windows.
const DaemonProfileMaxSeconds = 60

const (
	profileMutexFraction  = 10
	profileBlockRateNanos = 10_000
)

var daemonProfileTypes = []string{"cpu", "heap", "allocs", "goroutine", "mutex", "block"}

// safety: the CPU profiler and the mutex and block sampling rates are process-wide, so captures are too.
var profileCapture atomic.Bool

// safety: the runtime exposes no block rate to read back, so tests observe it through this seam.
var setBlockProfileRate = runtime.SetBlockProfileRate

// DaemonProfileTypes lists the profiles the local controller serves.
func DaemonProfileTypes() []string { return slices.Clone(daemonProfileTypes) }

// DaemonProfileTimed reports whether a profile type samples over a window rather than taking a snapshot.
func DaemonProfileTimed(kind string) bool { return kind == "cpu" || kind == "mutex" || kind == "block" }

func serveProfile(w http.ResponseWriter, r *http.Request) {
	if peer, _ := localhostwire.LocalPeer(r.Context()); peer.GOOS == "windows" {
		writeLoginFailure(w, &apierr.Error{Code: hosterr.UnsupportedRoute, Message: "controller profiles are served only over the Unix socket on Linux and macOS"})
		return
	}
	query := r.URL.Query()
	kind := query.Get("type")
	if !slices.Contains(daemonProfileTypes, kind) {
		writeLoginFailure(w, &apierr.Error{Code: apierr.BadRequest, Message: fmt.Sprintf("profile type %q is not served; use one of %s", kind, strings.Join(daemonProfileTypes, ", "))})
		return
	}
	window := 0
	raw, hasSeconds := query.Get("seconds"), query.Has("seconds")
	switch {
	case DaemonProfileTimed(kind):
		seconds, err := strconv.Atoi(raw)
		if err != nil || seconds < 1 || seconds > DaemonProfileMaxSeconds {
			writeLoginFailure(w, &apierr.Error{Code: apierr.BadRequest, Message: fmt.Sprintf("a %s profile needs seconds between 1 and %d", kind, DaemonProfileMaxSeconds)})
			return
		}
		window = seconds
	case hasSeconds:
		writeLoginFailure(w, &apierr.Error{Code: apierr.BadRequest, Message: fmt.Sprintf("a %s profile is a snapshot and takes no seconds", kind)})
		return
	}
	if !profileCapture.CompareAndSwap(false, true) {
		writeLoginFailure(w, &apierr.Error{Code: apierr.Conflict, Message: "another profile capture is running in this controller", Hint: "wait for it to finish, then try again"})
		return
	}
	var body bytes.Buffer
	err := captureProfile(r.Context(), &body, kind, time.Duration(window)*time.Second)
	// safety: release before writing, so a client that stops reading cannot hold the capture.
	profileCapture.Store(false)
	if err != nil {
		writeLoginFailure(w, &apierr.Error{Code: hosterr.Internal, Message: fmt.Sprintf("capture %s profile: %v", kind, err)})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(body.Bytes())
}

func captureProfile(ctx context.Context, w io.Writer, kind string, window time.Duration) error {
	if err := sampleProfileWindow(ctx, w, kind, window); err != nil || kind == "cpu" {
		return err
	}
	// safety: debug=0 aggregates goroutine stacks without argument values, unlike a debug=2 dump.
	return pprof.Lookup(kind).WriteTo(w, 0)
}

func sampleProfileWindow(ctx context.Context, w io.Writer, kind string, window time.Duration) error {
	switch kind {
	case "cpu":
		if err := pprof.StartCPUProfile(w); err != nil {
			return err
		}
		defer pprof.StopCPUProfile()
	case "mutex":
		previous := runtime.SetMutexProfileFraction(profileMutexFraction)
		defer runtime.SetMutexProfileFraction(previous)
	case "block":
		// safety: nothing else in this process sets a block rate, so off is the rate to restore.
		setBlockProfileRate(profileBlockRateNanos)
		defer setBlockProfileRate(0)
	default:
		return nil
	}
	return waitProfileWindow(ctx, window)
}

func waitProfileWindow(ctx context.Context, window time.Duration) error {
	timer := time.NewTimer(window)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
