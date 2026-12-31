package wingd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func runnerSupervisorHost(t *testing.T) crontimer.Host {
	t.Helper()
	root := t.TempDir()
	return crontimer.Host{
		GOOS: "linux", Home: root, SparkwingHome: filepath.Join(root, "state $cash%cash & quotes\""),
		Binary: filepath.Join(root, "sparkwing $cash%cash & quotes\""), PathEnv: "/bin:/custom path",
		Env: map[string]string{"CAPTURED": "value $cash%cash & quotes\"", "HOME": "/wrong"}, UID: 501,
	}
}

func TestLocalRunnerServiceNamesSeparateHomesAndInstances(t *testing.T) {
	a := LocalRunnerServiceName("/home/state", "instance")
	if a != LocalRunnerServiceName("/home/state/.", "instance") ||
		a == LocalRunnerServiceName("/home/other", "instance") ||
		a == LocalRunnerServiceName("/home/state", "other") {
		t.Fatal("runner service identity did not distinguish home and instance")
	}
	for _, ch := range LocalRunnerServiceName("/home/state", "unsafe / instance %") {
		if ch != '-' && (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') {
			t.Fatalf("unsafe service name character %q", ch)
		}
	}
}

func TestLocalRunnerSystemdManagerFailureNeverDetaches(t *testing.T) {
	for _, failing := range []string{"systemctl", "systemd-run"} {
		t.Run(failing, func(t *testing.T) {
			host := runnerSupervisorHost(t)
			var calls []string
			host.Exec = func(_ context.Context, name string, args ...string) (string, error) {
				calls = append(calls, name)
				if name == "systemctl" && !slices.Equal(args, []string{"--user", "show-environment"}) {
					t.Fatalf("manager probe = %q", args)
				}
				if name == failing {
					return "manager unavailable", errors.New("failed manager")
				}
				return "", nil
			}
			err := startLocalRunnerLinux(t.Context(), host, "instance", t.TempDir(), RunnerLimits{}, nil)
			message := "failed manager"
			if failing == "systemctl" {
				message = "the local runner cannot start: the systemd user manager is unreachable (manager unavailable)"
				var failure *apierr.Error
				if !errors.As(err, &failure) || !strings.Contains(failure.Hint, "systemctl --user status") || !strings.Contains(failure.Hint, "loginctl enable-linger") || !strings.Contains(failure.Hint, "run `sparkwing daemon stop` from that session") {
					t.Fatalf("unreachable manager gave no fix: %#v", err)
				}
			}
			if err == nil || !strings.Contains(err.Error(), message) {
				t.Fatalf("startup = %v; want %q", err, message)
			}
			want := []string{"systemctl"}
			if failing == "systemd-run" {
				want = append(want, "systemd-run")
			}
			if !slices.Equal(calls, want) {
				t.Fatalf("commands = %q; want %q", calls, want)
			}
			log := filepath.Join(host.SparkwingHome, "runners", LocalRunnerServiceName(host.SparkwingHome, "instance"), "runner.log")
			if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("manager failure attempted unmanaged launch: %v", err)
			}
		})
	}
}

func TestLocalRunnerSystemdKeepsLiteralArgvAndIndependentLifetime(t *testing.T) {
	host := runnerSupervisorHost(t)
	var launch []string
	host.Exec = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "systemd-run" {
			launch = slices.Clone(args)
		}
		return "", nil
	}
	if err := startLocalRunnerLinux(t.Context(), host, "instance", t.TempDir(), RunnerLimits{}, nil); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"--working-directory=" + host.SparkwingHome, "--user", "--service-type=exec", "--property=Restart=no", "--property=TimeoutStopSec=infinity", "--property=KillMode=mixed"} {
		if !slices.Contains(launch, arg) {
			t.Fatalf("missing %q in %q", arg, launch)
		}
	}
	dir := filepath.Join(host.SparkwingHome, "runners", LocalRunnerServiceName(host.SparkwingHome, "instance"))
	for _, property := range []string{"EnvironmentFile=" + filepath.Join(dir, "runner.env"), "StandardOutput=append:" + filepath.Join(dir, "runner.log")} {
		if !slices.Contains(launch, "--property="+property) {
			t.Fatalf("native property bytes changed: %q in %q", property, launch)
		}
	}
	for _, arg := range launch {
		if strings.Contains(arg, "BindsTo") || strings.Contains(arg, "PartOf") || strings.Contains(arg, "controller") || arg == "--scope" || arg == "--wait" || arg == "--pipe" {
			t.Fatalf("runner depends on invoking controller: %q", launch)
		}
	}
	index := slices.Index(launch, "--")
	want := []string{host.Binary}
	for _, arg := range localRunnerArguments(host, "instance")[1:] {
		want = append(want, strings.ReplaceAll(arg, "$", "$$"))
	}
	if index < 0 || !slices.Equal(launch[index+1:], want) {
		t.Fatalf("runner argv = %q; want %q", launch, want)
	}
	for _, arg := range launch {
		if strings.Contains(arg, host.Env["CAPTURED"]) {
			t.Fatal("captured environment exposed through manager argv")
		}
	}
}

func TestLocalRunnerSystemdInspectionFailureDoesNotLaunch(t *testing.T) {
	host := runnerSupervisorHost(t)
	host.Exec = func(context.Context, string, ...string) (string, error) {
		t.Fatal("manager contacted after failed boot inspection")
		return "", nil
	}
	marker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := startLocalRunnerLinux(t.Context(), host, "instance", marker, RunnerLimits{}, nil); err == nil {
		t.Fatal("non-directory boot marker accepted")
	}
	if err := startLocalRunnerLinux(t.Context(), host, "instance", filepath.Join(marker, "child"), RunnerLimits{}, nil); err == nil {
		t.Fatal("failed boot inspection accepted")
	}
}

func TestLocalRunnerSystemdEnvironmentFileKeepsQuotedValuesPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX environment-file quoting")
	}
	host := runnerSupervisorHost(t)
	host.Env["CAPTURED"] = " leading space\ncarriage\r tab\t slash\\ quotes\"' dollar$ percent% backtick` trailing "
	host.Exec = func(context.Context, string, ...string) (string, error) { return "", nil }
	if err := startLocalRunnerLinux(t.Context(), host, "instance", t.TempDir(), RunnerLimits{}, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(host.SparkwingHome, "runners", LocalRunnerServiceName(host.SparkwingHome, "instance"), "runner.env")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("environment file permissions = %o", got)
	}
	command := procenv.ControlCommand(nil, "/bin/sh", "-c", `. "$1"; printf '%s' "$CAPTURED"`, "read-environment", path)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("read environment file: %v: %s", err, output)
	}
	if string(output) != host.Env["CAPTURED"] {
		t.Fatalf("captured environment changed: %q", output)
	}
}

func TestLocalRunnerStartupEnvironmentRetiresWithoutRemovingLogs(t *testing.T) {
	host := runnerSupervisorHost(t)
	dir, err := localRunnerDirectory(host, "instance")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"runner.env", "runner.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("private"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveLocalRunnerStartupEnvironment(host.SparkwingHome, "instance"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "runner.env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup input retained: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "runner.log")); err != nil || string(data) != "private" {
		t.Fatalf("cleanup removed log: %q %v", data, err)
	}
}

func forcedStopHost(t *testing.T, kill func() (string, error), listed func() bool) (crontimer.Host, string) {
	t.Helper()
	host := runnerSupervisorHost(t)
	unit := LocalRunnerServiceName(host.SparkwingHome, "instance")
	environment := filepath.Join(host.SparkwingHome, "runners", unit, "runner.env")
	if err := os.MkdirAll(filepath.Dir(environment), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(environment, []byte("HOME=/fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	host.Stat = func(string) (os.FileInfo, error) { return os.Stat(host.Home) }
	host.Exec = func(_ context.Context, _ string, args ...string) (string, error) {
		if args[1] == "kill" {
			return kill()
		}
		if !listed() {
			return "[]", nil
		}
		return fmt.Sprintf(`[{"unit":%q}]`, unit+".service"), nil
	}
	return host, environment
}

func TestForcedStopTrustsTheUnitListOverAFailedKill(t *testing.T) {
	killed := false
	host, environment := forcedStopHost(t, func() (string, error) {
		killed = true
		return "No matching processes to kill", errors.New("exit status 1")
	}, func() bool { return !killed })
	if err := WaitLocalRunnerShutdown(t.Context(), host, true); err != nil {
		t.Fatalf("forced stop = %v, want success once the unit list is empty", err)
	}
	if _, err := os.Stat(environment); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup environment survived a forced stop: %v", err)
	}
}

func TestForcedStopReportsAKillThatKeepsFailing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host, _ := forcedStopHost(t, func() (string, error) {
			return "Access denied: job not found", errors.New("exit status 1")
		}, func() bool { return true })
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		err := WaitLocalRunnerShutdown(ctx, host, true)
		if err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), "Access denied") {
			t.Fatalf("forced stop = %v with the caller's wait at %v, want the kill failure while the caller waits", err, ctx.Err())
		}
	})
}

func TestForcedStopKeepsTheKillFailureWhenTheCallerLeavesDuringAKill(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	kills := 0
	host, _ := forcedStopHost(t, func() (string, error) {
		if kills++; kills == 1 {
			return "Access denied", errors.New("exit status 1")
		}
		cancel()
		return "", errors.New("signal: killed")
	}, func() bool { return true })
	if err := WaitLocalRunnerShutdown(ctx, host, true); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "Access denied") {
		t.Fatalf("forced stop = %v, want the cancellation and the first kill's refusal", err)
	}
}

func TestForcedStopKeepsTheKillFailureWhenTheCallerLeavesDuringAList(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	killed := false
	host, _ := forcedStopHost(t, func() (string, error) {
		killed = true
		return "Access denied", errors.New("exit status 1")
	}, func() bool { return true })
	answer := host.Exec
	host.Exec = func(callCtx context.Context, name string, args ...string) (string, error) {
		if killed && args[1] != "kill" {
			cancel()
			return "", callCtx.Err()
		}
		return answer(callCtx, name, args...)
	}
	if err := WaitLocalRunnerShutdown(ctx, host, true); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "Access denied") {
		t.Fatalf("forced stop = %v, want the cancellation and the kill failure", err)
	}
}
