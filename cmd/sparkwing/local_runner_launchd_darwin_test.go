package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/testmanager"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

// TestLocalRunnerLeavesNoLaunchdEntry runs the shipped binary under the real
// launchd, which keeps an exited job's entry until logout unless it is removed.
func TestLocalRunnerLeavesNoLaunchdEntry(t *testing.T) {
	testmanager.Require(t)
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	if err := exec.CommandContext(t.Context(), "/bin/launchctl", "print", domain).Run(); err != nil {
		t.Skipf("no GUI launchd domain: %v", err)
	}
	cli := filepath.Join(t.TempDir(), "sparkwing")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", cli, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	user := testhome.TempDir(t)
	home := filepath.Join(user, ".sparkwing")
	config := filepath.Join(user, "config.yaml")
	if err := os.WriteFile(config, []byte("dashboard:\n  address: 127.0.0.1:0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", user)
	t.Setenv("SPARKWING_CONFIG", config)
	t.Setenv("SPARKWING_HOME", home)
	sparkwing := func(ctx context.Context, args ...string) error {
		output, err := exec.CommandContext(ctx, cli, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("sparkwing %s: %w\n%s", strings.Join(args, " "), err, output)
		}
		return nil
	}
	var registry *wingdclient.LocalRunnerClient
	running := func(previous string) localhostwire.LocalRunnerInstance {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		var instance localhostwire.LocalRunnerInstance
		var lookup error
		if err := pollLocalRunner(ctx, func() bool {
			instance, lookup = registry.Active(ctx)
			return lookup == nil && instance.ID != previous
		}); err != nil {
			t.Fatalf("no new active runner: %+v %v %v", instance, lookup, err)
		}
		return instance
	}
	entry := func(id string) string { return domain + "/" + wingd.LocalRunnerServiceName(home, id) }
	registered := func(id string) bool {
		err := exec.CommandContext(t.Context(), "/bin/launchctl", "print", entry(id)).Run()
		if missing := new(exec.ExitError); err != nil && !errors.As(err, &missing) {
			t.Fatal(err)
		}
		return err == nil
	}
	requireGone := func(why, id string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := pollLocalRunner(ctx, func() bool { return !registered(id) }); err != nil {
			t.Errorf("%s: launchd still holds the runner's entry", why)
		}
	}
	var started []string
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := sparkwing(ctx, "daemon", "stop", "--force"); err != nil {
			t.Error(err)
		}
		for _, id := range started {
			if err := exec.CommandContext(ctx, "/bin/launchctl", "bootout", entry(id)).Run(); err != nil {
				t.Logf("nothing left to clean up for %s: %v", id, err)
			}
		}
	})

	if err := sparkwing(t.Context(), "daemon", "start"); err != nil {
		t.Fatal(err)
	}
	// safety: the controller records its socket name as it starts, so an earlier client dials a path nobody binds.
	var err error
	registry, err = wingdclient.NewLocalRunnerClient(home, installedVersion())
	if err != nil {
		t.Fatal(err)
	}
	crashed := running("")
	started = append(started, crashed.ID)
	if !registered(crashed.ID) {
		t.Fatal("the active runner has no launchd entry, so this test would prove nothing")
	}
	if err := syscall.Kill(crashed.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	replacement := running(crashed.ID)
	started = append(started, replacement.ID)
	requireGone("after a crash", crashed.ID)
	if !registered(replacement.ID) {
		t.Fatal("clearing the crashed runner removed its replacement")
	}
	if err := sparkwing(t.Context(), "daemon", "stop"); err != nil {
		t.Fatal(err)
	}
	requireGone("after a stop", replacement.ID)
}
