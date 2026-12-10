//go:build windows

package procgroup

import (
	"errors"
	"os/exec"

	"golang.org/x/sys/windows"
)

var errUnsupported = errors.New("exact process-group ownership is unavailable on Windows")

func platformSupport() error { return errUnsupported }

func configure(*exec.Cmd, bool) error { return errUnsupported }

func ignoreTermination() {}

func processTable(bool) ([]Info, error) { return nil, errUnsupported }

func waitLeaderExit(pid int) error {
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	_, err = windows.WaitForSingleObject(handle, windows.INFINITE)
	return err
}

func signalTerminate(int, bool, bool) error { return errUnsupported }

func signalKill(int, bool, bool) error { return errUnsupported }

func descendantsEmpty(int, bool, bool) (bool, error) { return false, errUnsupported }

func killLiveLeader(int) (bool, error) { return false, errUnsupported }

func signalOwnedTerminate(int, bool, bool) (bool, error) { return false, errUnsupported }
func terminationCaused(error, bool, bool) bool           { return false }
