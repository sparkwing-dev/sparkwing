package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const daemonLogTailLines = 8

const DaemonSpawnVerb = "run"

func defaultSpawn(home, version string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate own binary: %w", err)
	}
	return spawnDetached(self, home, version)
}

const hostStartGrace = 2 * time.Second

const hostStartPoll = 20 * time.Millisecond

var errNoDaemonHost = errors.New("wingd/client: no admission daemon is running and no sparkwing binary is available to host one")

var errDaemonHostFailed = errors.New("wingd/client: the daemon host binary exited without serving")

func spawnDetached(bin, home, version string) error {
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	bin, err = wingd.PrepareControllerExecutable(home, resolved)
	if err != nil {
		return err
	}
	if _, err := wingd.EnsureSocketPath(home); err != nil {
		return err
	}
	args := []string{"wingd", DaemonSpawnVerb}
	if home != "" {
		args = append(args, "--home", home)
	}
	if version != "" {
		args = append(args, "--version", version)
	}

	logF, logExisted := openDaemonLog(home)

	scope := runtime.GOOS == "linux" && os.Getenv("INVOCATION_ID") != ""
	name, commandArgs := daemonCommandLine(bin, args, scope)
	cmd := procenv.ControlCommand(os.Environ(), name, commandArgs...)
	cmd.Stdin = nil
	cmd.Stdout = logF
	cmd.Stderr = logF

	cmd.SysProcAttr = detachSysProcAttr()
	if err := cmd.Start(); err != nil {
		// safety: a log this spawn created and never wrote to would imply a
		// daemon ran here; leave the directory as it was found instead.
		discardUnusedDaemonLog(logF, home, logExisted)
		return fmt.Errorf("start daemon: %w", err)
	}
	if logF != nil {
		_ = logF.Close()
	}
	if err := watchHostStart(cmd, bin, home); err != nil {
		if scope {
			if failure := scopeManagerFailure(); failure != nil {
				return failure
			}
		}
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

const scopeManagerProbeTimeout = 5 * time.Second

// safety: systemd-run fails before sparkwing writes its log, so only the manager itself can say why.
func scopeManagerFailure() *apierr.Error {
	ctx, cancel := context.WithTimeout(context.Background(), scopeManagerProbeTimeout)
	defer cancel()
	output, err := procenv.ControlCommandContext(ctx, os.Environ(), "systemctl", "--user", "show-environment").CombinedOutput()
	var exit *exec.ExitError
	if err == nil || !errors.As(err, &exit) || strings.TrimSpace(string(output)) == "" {
		return nil
	}
	failure := wingd.UserManagerUnreachable("systemd-run --user --scope", string(output))
	failure.Hint = "This sparkwing runs inside a systemd service (INVOCATION_ID is set), so it starts the local controller in its own user scope. " + failure.Hint
	return failure
}

func daemonCommandLine(bin string, args []string, scope bool) (string, []string) {
	if scope {
		return "systemd-run", append([]string{"--user", "--scope", "--quiet", "--", bin}, args...)
	}
	return bin, args
}

func watchHostStart(cmd *exec.Cmd, bin, home string) error {
	sock, serr := wingd.SocketPath(home)
	if serr != nil {
		return nil
	}
	before, _ := os.Stat(sock)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline := time.Now().Add(hostStartGrace)
	for {
		select {
		case werr := <-exited:
			var exit *exec.ExitError
			if werr == nil || !errors.As(werr, &exit) {
				return nil
			}
			return hostExitedEarly(bin, home, exit)
		default:
		}
		if now, err := os.Stat(sock); err == nil && (before == nil || !os.SameFile(before, now)) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		time.Sleep(hostStartPoll)
	}
}

func hostExitedEarly(bin, home string, exit *exec.ExitError) error {
	if tail := daemonLogTail(home); tail != "" {
		if failure, err := hosterr.LastDiagnostic(tail); exit.ExitCode() > 0 && err == nil && failure.Code == apierr.BadRequest {
			return fmt.Errorf("%w: %w", errDaemonHostFailed, failure)
		}
		path, _ := wingd.LogPath(home)
		return fmt.Errorf("%w: %s %s (exit %d); %s:\n%s",
			errDaemonHostFailed, bin, exit.String(), exit.ExitCode(), path, tail)
	}
	return fmt.Errorf("%w: %s %s (exit %d)", errDaemonHostFailed, bin, exit.String(), exit.ExitCode())
}

func discardUnusedDaemonLog(logF *os.File, home string, existed bool) {
	if logF == nil {
		return
	}
	_ = logF.Close()
	if existed {
		return
	}
	if path, err := wingd.LogPath(home); err == nil {
		if fi, serr := os.Stat(path); serr == nil && fi.Size() == 0 {
			_ = os.Remove(path)
		}
	}
}

func openDaemonLog(home string) (f *os.File, existed bool) {
	path, err := wingd.LogPath(home)
	if err != nil {
		return nil, false
	}
	if dir, derr := wingd.StateDir(home); derr == nil {
		_ = os.MkdirAll(dir, 0o700)
	} else {
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	_, _ = wingd.RotateLogOverCap(home)
	_, serr := os.Stat(path)
	existed = serr == nil
	f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, existed
	}
	return f, existed
}

func daemonLogTail(home string) string {
	path, err := wingd.LogPath(home)
	if err != nil {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	const maxTailBytes = 64 << 10
	start := max(int64(0), fi.Size()-maxTailBytes)
	data, err := io.ReadAll(io.NewSectionReader(f, start, fi.Size()-start))
	if err != nil {
		return ""
	}
	trimmed := strings.TrimRight(string(data), "\n")
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) > daemonLogTailLines {
		lines = lines[len(lines)-daemonLogTailLines:]
	}
	return strings.Join(lines, "\n")
}
