package wingd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// LocalRunnerServiceName identifies one runner instance in one state home.
func LocalRunnerServiceName(home, id string) string {
	homeSum := sha256.Sum256([]byte(filepath.Clean(home)))
	idSum := sha256.Sum256([]byte(id))
	return "sparkwing-runner-" + hex.EncodeToString(homeSum[:8]) + "-" + hex.EncodeToString(idSum[:16])
}

// RemoveLocalRunnerStartupEnvironment removes private launcher inputs after the
// service manager has loaded them. Retired identities are never restarted.
func RemoveLocalRunnerStartupEnvironment(home, id string) error {
	return removeLocalRunnerStartupFiles(filepath.Join(home, "runners", LocalRunnerServiceName(home, id)))
}

func removeLocalRunnerStartupFiles(dir string) error {
	if err := os.Remove(filepath.Join(dir, "runner.env")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// StartLocalRunnerProcess starts an independently supervised runner. Cancellation
// bounds startup only; a launched runner drains through its own control protocol.
func StartLocalRunnerProcess(ctx context.Context, host crontimer.Host, id string, limits RunnerLimits, record func(localhostwire.LocalRunnerInstance)) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if id == "" || strings.ContainsAny(id, "\x00\r\n") {
		return fmt.Errorf("wingd: start local runner: instance %q must be a nonempty single line", id)
	}
	for _, path := range []struct{ name, value string }{{"home", host.Home}, {"Sparkwing home", host.SparkwingHome}, {"executable", host.Binary}} {
		if !filepath.IsAbs(path.value) || strings.ContainsAny(path.value, "\x00\r\n") {
			return fmt.Errorf("wingd: start local runner: %s %q must be an absolute single-line path", path.name, path.value)
		}
	}
	if _, err := localRunnerEnvironment(host); err != nil {
		return err
	}
	defer func() {
		if result != nil {
			result = errors.Join(result, RemoveLocalRunnerStartupEnvironment(host.SparkwingHome, id))
		}
	}()
	switch host.GOOS {
	case "linux":
		return startLocalRunnerLinux(ctx, host, id, "/run/systemd/system", limits, record)
	case "darwin", "windows":
		return startUnmanagedLocalRunner(ctx, host, id, record)
	default:
		return fmt.Errorf("wingd: local runner supervision is unavailable on %q", host.GOOS)
	}
}

func localRunnerArguments(host crontimer.Host, id string) []string {
	return []string{host.Binary, "wingd", "runner", "--home", host.SparkwingHome, "--instance", id}
}

func localRunnerEnvironment(host crontimer.Host) ([]string, error) {
	values := maps.Clone(host.Env)
	if values == nil {
		values = make(map[string]string)
	}
	values["HOME"], values["SPARKWING_HOME"], values["PATH"] = host.Home, host.SparkwingHome, host.PathEnv
	environment := make([]string, 0, len(values))
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if key == "" || strings.ContainsAny(key, "=\x00\r\n") {
			return nil, fmt.Errorf("wingd: start local runner: environment name %q is empty or holds =, NUL or a line break", key)
		}
		if strings.ContainsRune(values[key], 0) {
			return nil, fmt.Errorf("wingd: start local runner: the value of environment variable %q holds a NUL", key)
		}
		environment = append(environment, key+"="+values[key])
	}
	return environment, nil
}

func localRunnerDirectory(host crontimer.Host, id string) (string, error) {
	dir := filepath.Join(host.SparkwingHome, "runners", LocalRunnerServiceName(host.SparkwingHome, id))
	if err := fssecure.EnsureDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func runnerManagerCommand(ctx context.Context, host crontimer.Host, name string, args ...string) error {
	_, err := runnerManagerOutput(ctx, host, name, args...)
	return err
}

func runnerManagerOutput(ctx context.Context, host crontimer.Host, name string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var output string
	var err error
	if host.Exec != nil {
		output, err = host.Exec(ctx, name, args...)
	} else {
		environment, envErr := localRunnerEnvironment(host)
		if envErr != nil {
			return "", envErr
		}
		var body []byte
		body, err = procenv.ControlCommandContext(ctx, environment, name, args...).CombinedOutput()
		output = string(body)
	}
	if err != nil {
		return "", &runnerManagerError{command: strings.Join(append([]string{name}, args...), " "), err: err, output: strings.TrimSpace(output)}
	}
	return output, nil
}

type runnerManagerError struct {
	command, output string
	err             error
}

func (e *runnerManagerError) Error() string {
	return fmt.Sprintf("%s: %v: %s", e.command, e.err, e.output)
}

func (e *runnerManagerError) Unwrap() error { return e.err }

// UserManagerHint tells a user how to restore the systemd user manager that local runners and scoped controllers need.
const UserManagerHint = "Check it with `systemctl --user status` from your login session. " +
	"In an SSH or service session, run `loginctl enable-linger $USER` once, then start a new session."

// UserManagerUnreachable explains that what cannot start because this process cannot reach the systemd user
// manager. detail is the service manager's own message.
func UserManagerUnreachable(what, detail string) *apierr.Error {
	return &apierr.Error{
		Code:    hosterr.Unavailable,
		Message: fmt.Sprintf("%s: the systemd user manager is unreachable (%s)", what, strings.TrimSpace(detail)),
		Hint:    UserManagerHint,
	}
}

// safety: the controller keeps the environment it started with, so fixing the manager does not reach it; only a
// controller started from the repaired session can.
const controllerRestartHint = " Then run `sparkwing daemon stop` from that session, so the next sparkwing command starts a controller that can reach it."

func userManagerUnreachable(what string, err error) error {
	var manager *runnerManagerError
	if !errors.As(err, &manager) || manager.output == "" {
		return err
	}
	failure := UserManagerUnreachable(what, manager.output)
	failure.Hint += controllerRestartHint
	return failure
}

// WaitLocalRunnerShutdown verifies that supervised Linux runners have exited after
// the controller has joined its supervisor, including processes not yet registered.
func WaitLocalRunnerShutdown(ctx context.Context, host crontimer.Host, force bool) error {
	if host.GOOS != "linux" {
		return nil
	}
	if _, err := runnerHostStat(host, "/run/systemd/system"); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	name := LocalRunnerServiceName(host.SparkwingHome, "")
	prefix := name[:strings.LastIndex(name, "-")+1]
	const incomplete = "local runner shutdown is incomplete; supervised units still present: %s; retry %s: %w"
	// safety: a unit still starting accepts the kill within a few passes, and callers wait 30 s in all.
	const killPatience = 5 * time.Second
	var pending []string
	var refused error
	lastCleanPass := time.Now()
	retry := "sparkwing daemon stop"
	if force {
		retry += " --force"
	}
	for {
		output, err := runnerManagerOutput(ctx, host, "systemctl", "--user", "list-units", "--all", "--type=service", "--output=json", "--no-pager", prefix+"*.service")
		if err != nil {
			return errors.Join(userManagerUnreachable("could not confirm the local runner stopped",
				fmt.Errorf("local runner shutdown is incomplete; could not verify supervised units %s; retry %s: %w", strings.Join(pending, ", "), retry, err)), refused)
		}
		var units []struct {
			Unit string `json:"unit"`
		}
		if err := json.Unmarshal([]byte(output), &units); err != nil {
			return fmt.Errorf("local runner shutdown is incomplete; could not read supervised units: %w", err)
		}
		if units == nil {
			return errors.New("local runner shutdown is incomplete; supervised unit inventory is missing")
		}
		pending = pending[:0]
		for _, unit := range units {
			if !strings.HasPrefix(unit.Unit, prefix) || !strings.HasSuffix(unit.Unit, ".service") {
				return errors.New("local runner shutdown is incomplete; unexpected supervised unit identity")
			}
			pending = append(pending, unit.Unit)
		}
		if len(pending) == 0 {
			return nil
		}
		var killErr error
		if force {
			for _, unit := range pending {
				dir := strings.TrimSuffix(unit, ".service")
				if _, err := hex.DecodeString(strings.TrimPrefix(dir, prefix)); err != nil || len(dir) != len(name) {
					return errors.New("local runner shutdown is incomplete; invalid supervised unit identity")
				}
				killErr = errors.Join(killErr, runnerManagerCommand(ctx, host, "systemctl", "--user", "kill", "--signal=SIGKILL", unit))
				if err := removeLocalRunnerStartupFiles(filepath.Join(host.SparkwingHome, "runners", dir)); err != nil {
					return err
				}
			}
		}
		if ctx.Err() == nil {
			refused = killErr
		}
		// safety: a unit that exits or has no process yet also refuses the kill, so only the next list decides.
		if refused == nil {
			lastCleanPass = time.Now()
		} else if time.Since(lastCleanPass) >= killPatience {
			return fmt.Errorf(incomplete, strings.Join(pending, ", "), retry, refused)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf(incomplete, strings.Join(pending, ", "), retry, errors.Join(ctx.Err(), refused))
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func runnerHostStat(host crontimer.Host, path string) (os.FileInfo, error) {
	if host.Stat != nil {
		return host.Stat(path)
	}
	return os.Stat(path)
}

func startLocalRunnerLinux(ctx context.Context, host crontimer.Host, id, bootPath string, limits RunnerLimits, record func(localhostwire.LocalRunnerInstance)) error {
	info, err := runnerHostStat(host, bootPath)
	if errors.Is(err, os.ErrNotExist) {
		return startUnmanagedLocalRunner(ctx, host, id, record)
	}
	if err != nil {
		return fmt.Errorf("wingd: inspect systemd boot: %w", err)
	}
	if !info.IsDir() {
		return errors.New("wingd: systemd boot marker is not a directory")
	}
	if err := runnerManagerCommand(ctx, host, "systemctl", "--user", "show-environment"); err != nil {
		return userManagerUnreachable("the local runner cannot start", err)
	}
	dir, err := localRunnerDirectory(host, id)
	if err != nil {
		return err
	}
	log := filepath.Join(dir, "runner.log")
	environmentPath := filepath.Join(dir, "runner.env")
	environment, err := localRunnerEnvironment(host)
	if err != nil {
		return err
	}
	var body strings.Builder
	quote := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$", "`", "\\`")
	for _, assignment := range environment {
		key, value, _ := strings.Cut(assignment, "=")
		body.WriteString(key + "=\"" + quote.Replace(value) + "\"\n")
	}
	if err := fssecure.WriteFile(environmentPath, []byte(body.String())); err != nil {
		return err
	}
	args := []string{
		"--user", "--unit=" + LocalRunnerServiceName(host.SparkwingHome, id),
		"--working-directory=" + host.SparkwingHome,
		"--collect", "--service-type=exec", "--property=Restart=no", "--property=TimeoutStopSec=infinity",
		"--property=KillMode=mixed",
		"--property=EnvironmentFile=" + environmentPath,
		"--property=StandardOutput=append:" + log, "--property=StandardError=append:" + log,
	}
	command := []string{"--", host.Binary}
	// safety: systemd expands dollar signs in argv independently of the environment-file parser.
	for _, arg := range localRunnerArguments(host, id)[1:] {
		command = append(command, strings.ReplaceAll(arg, "$", "$$"))
	}
	limited := limits.systemdArguments()
	if len(limited) == 0 {
		return runnerManagerCommand(ctx, host, "systemd-run", slices.Concat(args, command)...)
	}
	err = runnerManagerCommand(ctx, host, "systemd-run", slices.Concat(args, limited, command)...)
	if err == nil {
		return nil
	}
	// safety: a manager that refuses a resource property must not cost the user their runner;
	// queue status reads the runner's limits back and reports the budget as not enforced.
	slog.Warn("local runner started without the budget's OS limits", "err", err)
	return runnerManagerCommand(ctx, host, "systemd-run", slices.Concat(args, command)...)
}
