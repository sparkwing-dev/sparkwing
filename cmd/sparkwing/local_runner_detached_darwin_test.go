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
	"github.com/sparkwing-dev/sparkwing/internal/runners/service/unitfile"
	"github.com/sparkwing-dev/sparkwing/internal/testmanager"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

// TestLocalRunnerOutlivesAControllerThatLaunchdStops runs the shipped binary as a real launchd job, which
// kills the job's process group whenever the controller ends.
func TestLocalRunnerOutlivesAControllerThatLaunchdStops(t *testing.T) {
	testmanager.Require(t)
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	launchctl := func(ctx context.Context, args ...string) (string, error) {
		output, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput()
		return string(output), err
	}
	if _, err := launchctl(t.Context(), "print", domain); err != nil {
		t.Fatalf("this test needs a desktop login session: %v", err)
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
	label := "sparkwing-test-controller-" + filepath.Base(filepath.Dir(cli)) + fmt.Sprint(os.Getpid())
	plist := filepath.Join(user, "controller.plist")
	body := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>wingd</string><string>run</string><string>--home</string><string>%s</string></array>
<key>EnvironmentVariables</key><dict><key>HOME</key><string>%s</string><key>PATH</key><string>%s</string><key>SPARKWING_CONFIG</key><string>%s</string></dict>
<key>StandardErrorPath</key><string>%s</string><key>RunAtLoad</key><true/><key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict></dict></plist>`,
		label, unitfile.XMLText(cli), unitfile.XMLText(home), unitfile.XMLText(user), unitfile.XMLText(os.Getenv("PATH")), unitfile.XMLText(config), unitfile.XMLText(filepath.Join(user, "controller.log")))
	if err := os.WriteFile(plist, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if output, err := exec.CommandContext(ctx, cli, "daemon", "stop", "--force").CombinedOutput(); err != nil {
			t.Logf("force stop: %v\n%s", err, output)
		}
		if output, err := launchctl(ctx, "bootout", domain+"/"+label); err != nil {
			t.Logf("controller already unloaded: %v %s", err, output)
		}
	})
	bootstrap := func() {
		t.Helper()
		if output, err := launchctl(t.Context(), "bootstrap", domain, plist); err != nil {
			t.Fatalf("bootstrap: %v %s", err, output)
		}
	}
	await := func(what string, condition func(context.Context) bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if err := pollLocalRunner(ctx, func() bool { return condition(ctx) }); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	loadedPID := func(ctx context.Context) int {
		output, err := launchctl(ctx, "print", domain+"/"+label)
		if err != nil {
			return 0
		}
		var pid int
		for line := range strings.Lines(output) {
			if _, err := fmt.Sscanf(strings.TrimSpace(line), "pid = %d", &pid); err == nil {
				return pid
			}
		}
		return 0
	}

	controllerPID := func() int {
		t.Helper()
		pid := loadedPID(t.Context())
		// safety: signaling pid 0 would kill this test's own process group.
		if pid <= 0 {
			t.Fatal("launchd reports no running controller")
		}
		return pid
	}

	bootstrap()
	var registry *wingdclient.LocalRunnerClient
	active := func(ctx context.Context) (localhostwire.LocalRunnerInstance, bool) {
		// safety: the controller records its socket name as it starts, so an earlier client dials a path nobody binds.
		if registry == nil {
			if status := exec.CommandContext(ctx, cli, "daemon", "status"); status.Run() != nil {
				return localhostwire.LocalRunnerInstance{}, false
			}
			created, err := wingdclient.NewLocalRunnerClient(home, installedVersion())
			if err != nil {
				return localhostwire.LocalRunnerInstance{}, false
			}
			registry = created
		}
		instance, err := registry.Active(ctx)
		return instance, err == nil
	}
	var runner localhostwire.LocalRunnerInstance
	await("no active runner", func(ctx context.Context) bool {
		var ok bool
		runner, ok = active(ctx)
		return ok
	})
	if session, err := syscall.Getsid(runner.PID); err != nil || session != runner.PID {
		t.Errorf("runner %d is in session %d, %v; want its own", runner.PID, session, err)
	}
	entries, err := launchctl(t.Context(), "list")
	if err != nil {
		t.Fatal(err)
	}
	if entry := wingd.LocalRunnerServiceName(home, runner.ID); strings.Contains(entries, entry) {
		t.Errorf("launchd holds an entry for the runner: %s", entry)
	}
	kept := func(after string) {
		t.Helper()
		alive, err := wingd.LocalRunnerProcessAlive(runner)
		if err != nil || !alive {
			t.Fatalf("the runner did not survive %s: alive=%t %v", after, alive, err)
		}
		await("no controller returned after "+after, func(ctx context.Context) bool {
			instance, ok := active(ctx)
			if ok && instance.ID != runner.ID {
				t.Fatalf("the controller replaced its runner after %s", after)
			}
			return ok
		})
	}

	crashed := controllerPID()
	if err := syscall.Kill(crashed, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	await("launchd did not restart the controller", func(ctx context.Context) bool {
		pid := loadedPID(ctx)
		return pid != 0 && pid != crashed
	})
	kept("a controller crash")

	stopped := controllerPID()
	if output, err := launchctl(t.Context(), "bootout", domain+"/"+label); err != nil {
		t.Fatalf("bootout: %v %s", err, output)
	}
	await("the controller outlived its launchd job", func(context.Context) bool {
		return errors.Is(syscall.Kill(stopped, 0), syscall.ESRCH)
	})
	bootstrap()
	kept("launchd stopping the controller")

	if output, err := exec.CommandContext(t.Context(), cli, "daemon", "stop", "--force").CombinedOutput(); err != nil {
		t.Fatalf("force stop: %v\n%s", err, output)
	}
	await("a forced stop left the runner alive", func(context.Context) bool {
		alive, err := wingd.LocalRunnerProcessAlive(runner)
		return err == nil && !alive
	})
}
