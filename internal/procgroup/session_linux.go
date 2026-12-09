//go:build linux

package procgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func guardedSessionSupport() error { return nil }

func sessionIdentity(pid int) (int, string, error) {
	return sessionIdentityRead(pid, os.ReadFile, false)
}

// LiveProcessBirth returns the birth token of a process still executing.
func LiveProcessBirth(pid int) (string, error) {
	_, birth, err := sessionIdentityRead(pid, os.ReadFile, true)
	return birth, err
}

func sessionIdentityRead(pid int, readFile func(string) ([]byte, error), liveOnly bool) (int, string, error) {
	data, err := readFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return 0, "", fmt.Errorf("%w: process %d", ErrProcessAbsent, pid)
		}
		return 0, "", err
	}
	line := string(data)
	rparen := strings.LastIndexByte(line, ')')
	if rparen < 0 || rparen+2 >= len(line) {
		return 0, "", fmt.Errorf("malformed process stat for %d", pid)
	}
	fields := strings.Fields(line[rparen+2:])
	if len(fields) < 20 {
		return 0, "", fmt.Errorf("short process stat for %d", pid)
	}
	if liveOnly && (Info{State: fields[0]}).Terminated() {
		return 0, "", fmt.Errorf("%w: process %d exited", ErrProcessAbsent, pid)
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("process %d start time: %w", pid, err)
	}
	sid, err := unix.Getsid(pid)
	if errors.Is(err, syscall.ESRCH) {
		return 0, "", fmt.Errorf("%w: process %d", ErrProcessAbsent, pid)
	}
	if err != nil {
		return 0, "", err
	}
	return sid, strconv.FormatUint(start, 10), nil
}

func signalGuardSession(sessionID int, kill bool) error {
	signal := syscall.SIGTERM
	if kill {
		signal = syscall.SIGKILL
	}
	return signalSession(sessionID, signal)
}
