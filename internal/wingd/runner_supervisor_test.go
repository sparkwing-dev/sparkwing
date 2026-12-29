package wingd

import (
	"context"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runners/service/unitfile"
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

func TestLocalRunnerLaunchdCapturesArgvAndDoesNotResurrectInstance(t *testing.T) {
	host := runnerSupervisorHost(t)
	host.GOOS = "darwin"
	var launch []string
	host.Exec = func(_ context.Context, name string, args ...string) (string, error) {
		launch = append([]string{name}, args...)
		return "", nil
	}
	if err := StartLocalRunnerProcess(t.Context(), host, "instance", RunnerLimits{}, nil); err != nil {
		t.Fatal(err)
	}
	if len(launch) != 4 || !slices.Equal(launch[:3], []string{"launchctl", "bootstrap", "gui/501"}) {
		t.Fatalf("launchd invocation = %q", launch)
	}
	body, err := os.ReadFile(launch[3])
	if err != nil {
		t.Fatal(err)
	}
	if got := unitfile.Arguments("darwin", string(body)); !slices.Equal(got, localRunnerArguments(host, "instance")) {
		t.Fatalf("plist argv = %q", got)
	}
	var document any
	if err := xml.Unmarshal(body, &document); err != nil {
		t.Fatalf("invalid launch agent XML: %v", err)
	}
	for _, fragment := range []string{
		"<key>KeepAlive</key><false/>", "<key>ExitTimeOut</key><integer>0</integer>",
		"<key>HOME</key><string>" + unitfile.XMLText(host.Home),
		"<key>CAPTURED</key><string>value $cash%cash &amp; quotes&#34;",
	} {
		if !strings.Contains(string(body), fragment) {
			t.Fatalf("missing launchd contract %q in %s", fragment, body)
		}
	}
}

func TestLocalRunnerStartupEnvironmentRetiresWithoutRemovingLogs(t *testing.T) {
	host := runnerSupervisorHost(t)
	dir, err := localRunnerDirectory(host, "instance")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"runner.env", "runner.plist", "runner.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("private"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveLocalRunnerStartupEnvironment(host.SparkwingHome, "instance"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"runner.env", "runner.plist"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("startup input retained: %s %v", name, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "runner.log")); err != nil || string(data) != "private" {
		t.Fatalf("cleanup removed log: %q %v", data, err)
	}
}

func TestLocalRunnerLaunchdFallsBackToUserDomainWithoutGUILogin(t *testing.T) {
	host := runnerSupervisorHost(t)
	host.GOOS = "darwin"
	var domains []string
	host.Exec = func(_ context.Context, name string, args ...string) (string, error) {
		domains = append(domains, args[1])
		if args[1] == "gui/501" {
			return "Bootstrap failed: 125: Domain does not support specified action", errors.New("exit status 125")
		}
		return "", nil
	}
	if err := StartLocalRunnerProcess(t.Context(), host, "instance", RunnerLimits{}, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(domains, []string{"gui/501", "user/501"}) {
		t.Fatalf("launchd domains = %q", domains)
	}
	if _, err := os.Stat(filepath.Join(host.SparkwingHome, "runners", LocalRunnerServiceName(host.SparkwingHome, "instance"), "runner.plist")); err != nil {
		t.Fatalf("user-domain agent lost its plist: %v", err)
	}
}

func TestLocalRunnerAgentWorkingDirectoryUsesStateHome(t *testing.T) {
	host := runnerSupervisorHost(t)
	body, err := localRunnerAgent(host, "instance", filepath.Join(host.SparkwingHome, "runner.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("rendered local runner agent:\n%s", body)
	if want := "<key>WorkingDirectory</key><string>" + unitfile.XMLText(host.SparkwingHome) + "</string>"; !strings.Contains(body, want) {
		t.Fatalf("missing state working directory %q:\n%s", want, body)
	}
}

func TestLocalRunnerAgentRaisesItsFileDescriptorLimit(t *testing.T) {
	host := runnerSupervisorHost(t)
	body, err := localRunnerAgent(host, "instance", filepath.Join(host.SparkwingHome, "runner.log"))
	if err != nil {
		t.Fatal(err)
	}
	const limits = "<key>SoftResourceLimits</key><dict><key>NumberOfFiles</key><integer>4096</integer></dict>"
	if !strings.Contains(body, limits) {
		t.Fatalf("missing runner file descriptor limit:\n%s", body)
	}
}

func TestRemoveLocalRunnerServiceFindsTheEntryInEitherDomain(t *testing.T) {
	host := runnerSupervisorHost(t)
	name := LocalRunnerServiceName(host.SparkwingHome, "instance")
	missing := errors.New("exit status 3")
	for _, test := range []struct {
		name, goos string
		replies    map[string]string
		want       []string
		fails      bool
	}{
		{name: "gui", goos: "darwin", want: []string{"gui"}},
		{name: "user", goos: "darwin", replies: map[string]string{"gui": "Boot-out failed: 3: No such process"}, want: []string{"gui", "user"}},
		{name: "already gone", goos: "darwin", replies: map[string]string{"gui": "Boot-out failed: 3: No such process", "user": "Boot-out failed: 3: No such process"}, want: []string{"gui", "user"}},
		{name: "refused", goos: "darwin", replies: map[string]string{"gui": "Boot-out failed: 1: Operation not permitted", "user": "Boot-out failed: 3: No such process"}, want: []string{"gui", "user"}, fails: true},
		{name: "systemd collects its own", goos: "linux"},
	} {
		t.Run(test.name, func(t *testing.T) {
			host.GOOS = test.goos
			var domains []string
			host.Exec = func(_ context.Context, command string, args ...string) (string, error) {
				domain, rest, _ := strings.Cut(args[1], "/")
				if command != "launchctl" || args[0] != "bootout" || rest != "501/"+name {
					t.Fatalf("command = %s %q", command, args)
				}
				domains = append(domains, domain)
				if reply := test.replies[domain]; reply != "" {
					return reply, missing
				}
				return "", nil
			}
			if err := RemoveLocalRunnerService(t.Context(), host, "instance"); (err != nil) != test.fails {
				t.Fatalf("remove = %v; want failure %v", err, test.fails)
			}
			if !slices.Equal(domains, test.want) {
				t.Fatalf("domains = %q; want %q", domains, test.want)
			}
		})
	}
}
