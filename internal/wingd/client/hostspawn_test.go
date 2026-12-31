package client

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestDaemonStartupPreservesConfigurationRefusal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a Unix shell executable")
	}
	home := shortHome(t)
	bin := filepath.Join(t.TempDir(), "sparkwing")
	const repair = "restore the existing key or set SPARKWING_SECRETS_KEY_FILE to a private key file inside SPARKWING_HOME"
	script := "#!/bin/sh\nprintf '%s\\n' '{\"error\":{\"code\":\"bad_request\",\"message\":\"local key is unavailable\",\"hint\":\"" + repair + "\"}}' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := EnsureDaemon(t.Context(), Options{Home: home, Spawn: func(home, version string) error {
		return spawnDetached(bin, home, version)
	}, NoTakeover: true, DialTimeout: 200 * time.Millisecond, Backoff: 10 * time.Millisecond})
	var failure *apierr.Error
	if !errors.As(err, &failure) || failure.Code != apierr.BadRequest || failure.Message != "local key is unavailable" || failure.Hint != repair {
		t.Fatalf("startup configuration refusal lost its class or repair: %v", err)
	}
	if !errors.Is(err, errDaemonHostFailed) || strings.Contains(err.Error(), `{"error"`) {
		t.Fatalf("startup lost its failure cause or nested a JSON envelope: %v", err)
	}
}

func TestSpawnUnstartableHostNamesTheExecutable(t *testing.T) {
	home := shortHome(t)
	missing := filepath.Join(t.TempDir(), "sparkwign")
	spawn := func(home, version string) error { return spawnDetached(missing, home, version) }
	namesMissingExecutable := func(err error) bool {
		var lookup *exec.Error
		if errors.As(err, &lookup) {
			return lookup.Name == missing && (errors.Is(lookup.Err, exec.ErrNotFound) || errors.Is(lookup.Err, os.ErrNotExist))
		}
		var start *os.PathError
		return errors.As(err, &start) && start.Path == missing && errors.Is(start.Err, os.ErrNotExist)
	}
	err := spawn(home, "")
	if !namesMissingExecutable(err) {
		t.Fatalf("spawn error = %v, want missing executable %s", err, missing)
	}

	_, cerr := EnsureDaemon(context.Background(), Options{
		Home:        home,
		Spawn:       spawn,
		NoTakeover:  true,
		DialTimeout: 200 * time.Millisecond,
		Backoff:     10 * time.Millisecond,
	})
	if !namesMissingExecutable(cerr) {
		t.Fatalf("connect error = %v, want missing executable %s", cerr, missing)
	}
	if errors.Is(cerr, errDaemonUnreachable) {
		t.Fatal("a bad host binary was reported as an unreachable daemon")
	}
}

func TestSpawn_HostThatExitsImmediatelyFailsFast(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture below is a unix shell script")
	}
	home := shortHome(t)
	bin := filepath.Join(t.TempDir(), "sparkwing")
	script := "#!/bin/sh\necho 'wingd: unknown subcommand \"" + DaemonSpawnVerb + "\"' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fixture host: %v", err)
	}
	spawn := func(home, version string) error { return spawnDetached(bin, home, version) }

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := EnsureDaemon(ctx, Options{
		Home:        home,
		Spawn:       spawn,
		NoTakeover:  true,
		DialTimeout: 200 * time.Millisecond,
		Backoff:     10 * time.Millisecond,
	})
	if !errors.Is(err, errDaemonHostFailed) {
		t.Fatalf("error %v does not match errDaemonHostFailed", err)
	}
	for _, want := range []string{bin, "unknown subcommand"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q omits %q -- it must name the binary and carry the host's reason", err.Error(), want)
		}
	}
}

func TestSpawn_FailedStartLeavesNoEmptyDaemonLog(t *testing.T) {
	home := shortHome(t)
	logPath, err := wingd.LogPath(home)
	if err != nil {
		t.Fatalf("log path: %v", err)
	}
	if serr := spawnDetached(filepath.Join(t.TempDir(), "not-a-binary"), home, ""); serr == nil {
		t.Fatal("spawning a nonexistent binary succeeded")
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatalf("a spawn that never started a process left a daemon log at %s", logPath)
	}
}

func TestEnsureDaemon_NoTakeoverAcceptsSameSourceDaemon(t *testing.T) {
	home := shortHome(t)
	var spawns atomic.Int32
	inProcess := spawnInProcess(t, home)
	spawn := func(h, v string) error {
		spawns.Add(1)
		return inProcess(h, v)
	}
	_, err := EnsureDaemon(context.Background(), Options{
		Home:        home,
		Version:     "v2.0.0",
		Spawn:       spawn,
		NoTakeover:  true,
		DialTimeout: 500 * time.Millisecond,
		Backoff:     20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("ensure daemon error = %v, want success", err)
	}
	if n := spawns.Load(); n != 1 {
		t.Fatalf("spawn fired %d times, want exactly the initial bring-up", n)
	}
}

func oneShotDaemon(t *testing.T, home string, ack wingwire.HelloAck) <-chan string {
	t.Helper()
	requests := make(chan string, 8)
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == controllerPath+"probe" {
			writeHTTPFixture(w, ack)
			requests <- ""
			return
		}
		requests <- r.URL.Path
		http.NotFound(w, r)
	}))
	return requests
}

func TestEnsureDaemon_NoTakeoverNeverSelfExecs(t *testing.T) {
	home := shortHome(t)
	_, err := EnsureDaemon(context.Background(), Options{
		Home:        home,
		NoTakeover:  true,
		DialTimeout: 200 * time.Millisecond,
		Backoff:     10 * time.Millisecond,
	})
	if !errors.Is(err, errNoDaemonHost) {
		t.Fatalf("error %v does not match errNoDaemonHost; an unwired no-takeover client fell back to self-exec", err)
	}
}

func TestDetachedManagedControllerLaunchesRetainedExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a Unix shell executable")
	}
	t.Setenv("INVOCATION_ID", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	bin := filepath.Join(root, "sparkwing")
	script := []byte("#!/bin/sh\necho \"launched $0\" >&2\nexit 1\n")
	if err := os.WriteFile(bin, script, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(script))
	if err := os.WriteFile(filepath.Join(root, ".home.sparkwing-owner.sha256"), []byte("controller "+digest+"\nrestore "+digest+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = spawnDetached(bin, home, "v1.2.3")
	retained := filepath.Join(root, ".home.sparkwing-owner.builds", digest)
	if err == nil || !strings.Contains(err.Error(), "launched "+retained) {
		t.Fatalf("expected the retained executable to run, got %v", err)
	}
}
