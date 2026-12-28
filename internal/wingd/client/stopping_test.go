package client

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/apierrhttp"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestStopReturnsTheControllersBackgroundStopUnchanged(t *testing.T) {
	home := shortHome(t)
	sent := &apierr.Error{Code: "unavailable", Message: "local runner R (pid 7) is still finishing held work; the local controller stops on its own once that runner exits", Hint: "Run `sparkwing daemon status` to check."}
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != controllerPath+"drain" || r.URL.Query().Get("runner") != "retire" {
			http.NotFound(w, r)
			return
		}
		_ = apierrhttp.Write(w, sent)
	}))
	err := Stop(t.Context(), Options{Home: home, RetireRunner: true})
	var failure *apierr.Error
	if !errors.As(err, &failure) || err.Error() != sent.Message || failure.Hint != sent.Hint {
		t.Fatalf("stop = %v (%#v); want the controller's explanation unchanged", err, failure)
	}
}

func TestEnsureDaemonNamesAControllerStillStopping(t *testing.T) {
	home := shortHome(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var probes atomic.Int32
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != controllerPath+"probe" {
			http.NotFound(w, r)
			return
		}
		if probes.Add(1) == 3 {
			cancel()
		}
		writeHTTPFixture(w, wingwire.HelloAck{ProtocolMajor: wingd.ProtocolMajor, NativeProtocolMajor: wingd.ProtocolMajor, BinaryVersion: "test", BuildIdentity: wingwire.BuildIdentity, Draining: true})
	}))
	_, err := EnsureDaemon(ctx, Options{Home: home, Version: "test", Spawn: func(string, string) error { t.Error("spawned over a stopping controller"); return nil }})
	var failure *apierr.Error
	if !errors.Is(err, context.Canceled) || !errors.As(err, &failure) || failure.Message != "the local controller is still stopping" || !strings.Contains(failure.Hint, "sparkwing daemon status") {
		t.Fatalf("wait on a stopping controller = %v", err)
	}
}

func TestEnsureDaemonAdmitsOnlyTheRunAStoppingControllerStillHolds(t *testing.T) {
	const held = "remote/a.b&c"
	for _, tc := range []struct {
		run  wingwire.RunID
		wait bool
	}{{held, false}, {"new", true}} {
		t.Run(string(tc.run), func(t *testing.T) {
			home := shortHome(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var probes atomic.Int32
			serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if probes.Add(1) == 3 {
					cancel()
				}
				writeHTTPFixture(w, wingwire.HelloAck{ProtocolMajor: wingd.ProtocolMajor, NativeProtocolMajor: wingd.ProtocolMajor, BinaryVersion: "test", BuildIdentity: wingwire.BuildIdentity, Draining: r.URL.Query().Get("run") != held})
			}))
			cl, err := EnsureDaemon(ctx, Options{Home: home, Version: "test", Run: tc.run, Spawn: func(string, string) error { t.Error("spawned over a stopping controller"); return nil }})
			if tc.wait {
				if !errors.Is(err, errControllerStillStopping) {
					t.Fatalf("connect for a run the controller does not hold = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal("connect for a held run:", err)
			}
			if err := cl.Close(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestEnsureDaemonDropsStoppingOnceTheControllerIsGone(t *testing.T) {
	home := shortHome(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sock, err := wingd.EnsureSocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := wingd.ListenSocket(wingd.APISocketBeside(sock))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeHTTPFixture(w, wingwire.HelloAck{ProtocolMajor: wingd.ProtocolMajor, NativeProtocolMajor: wingd.ProtocolMajor, BinaryVersion: "test", BuildIdentity: wingwire.BuildIdentity, Draining: true})
		// safety: the controller exits right after answering, as a finished stop does.
		go func() { _ = server.Close() }()
	})
	served := make(chan struct{})
	go func() { defer close(served); _ = server.Serve(listener) }()
	_, err = EnsureDaemon(ctx, Options{Home: home, Version: "test", Spawn: func(string, string) error { cancel(); return nil }})
	<-served
	var failure *apierr.Error
	if err == nil || errors.As(err, &failure) && failure.Message == errControllerStillStopping.Message {
		t.Fatalf("connect after the controller exited = %v", err)
	}
}

func TestForcedStopRefusesAnOlderControllerWithoutDraining(t *testing.T) {
	home := shortHome(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SPARKWING_HOME", home)
	requested := make(chan string, 4)
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- r.URL.RequestURI()
		http.NotFound(w, r)
	}))
	err := Stop(t.Context(), Options{Home: home, ForceRunner: true})
	var failure *apierr.Error
	if !errors.As(err, &failure) || !strings.Contains(failure.Message, "predates daemon stop --force") || !strings.Contains(failure.Hint, "daemon restart --force") {
		t.Fatalf("forced stop against an old controller = %v", err)
	}
	if path := <-requested; path != controllerPath+"drain-force" {
		t.Fatalf("force sent %q to an older controller", path)
	}
	select {
	case path := <-requested:
		t.Fatalf("force retried against the older controller at %q", path)
	default:
	}
}
