//go:build !windows

package procgroup

import (
	"errors"
	"fmt"
	"os/exec"
	"os/signal"
	"syscall"
)

func platformSupport() error { return nil }

func configure(cmd *exec.Cmd, session bool) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: !session, Setsid: session}
	return nil
}

func ignoreTermination() { signal.Ignore(syscall.SIGTERM) }

func validateAnchor(leader int, exited bool) error {
	if leader <= 1 || leader == syscall.Getpgrp() {
		return fmt.Errorf("refusing unsafe process group %d", leader)
	}
	if exited {
		return nil
	}
	pgid, err := syscall.Getpgid(leader)
	if err != nil {
		return fmt.Errorf("ownership anchor %d unavailable: %w", leader, err)
	}
	if pgid != leader {
		return fmt.Errorf("ownership anchor %d moved to process group %d", leader, pgid)
	}
	return nil
}

func sendSignal(leader int, exited bool, sig syscall.Signal) error {
	_, err := sendRecordedSignal(leader, exited, sig)
	return err
}

func sendRecordedSignal(leader int, exited bool, sig syscall.Signal) (bool, error) {
	if err := validateAnchor(leader, exited); err != nil && !errors.Is(err, syscall.ESRCH) {
		return false, err
	}
	err := syscall.Kill(-leader, sig)
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM) {
		return false, nil
	}
	return err == nil, err
}

func signalOwnedTerminate(leader int, exited, session bool) (bool, error) {
	alreadyExited, observeErr := leaderExitedNow(leader)
	var sent bool
	var err error
	if session {
		sent, err = signalRecordedSession(leader, syscall.SIGTERM)
	} else {
		sent, err = sendRecordedSignal(leader, exited, syscall.SIGTERM)
	}
	// safety: an external death between this non-reaping check and the signal cannot be distinguished during shutdown.
	return observeErr == nil && !alreadyExited && sent, errors.Join(observeErr, err)
}

func terminationCaused(err error, term, kill bool) bool {
	exit, ok := err.(*exec.ExitError) //nolint:errorlint // Joined failures must retain every error.
	if !ok {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && (term && status.Signal() == syscall.SIGTERM || kill && status.Signal() == syscall.SIGKILL)
}

func signalTerminate(leader int, exited, session bool) error {
	if session {
		return signalSession(leader, syscall.SIGTERM)
	}
	return sendSignal(leader, exited, syscall.SIGTERM)
}

func signalKill(leader int, exited, session bool) error {
	if session {
		return signalSession(leader, syscall.SIGKILL)
	}
	return sendSignal(leader, exited, syscall.SIGKILL)
}

func descendantsEmpty(cleanup *sessionCleanup, leader int, exited, session bool) (bool, error) {
	if session {
		return cleanup.settleExits(func(processes []Info) (bool, error) {
			return descendantsEmptyInTable(processes, leader, true), nil
		})
	}
	if err := validateAnchor(leader, exited); err != nil {
		return false, err
	}
	processes, err := processTable(false)
	if err != nil {
		return false, err
	}
	return descendantsEmptyInTable(processes, leader, false), nil
}

func signalSession(leader int, sig syscall.Signal) error {
	_, err := signalRecordedSession(leader, sig)
	return err
}

func signalRecordedSession(leader int, sig syscall.Signal) (bool, error) {
	if leader <= 1 || leader == syscall.Getpgrp() {
		return false, fmt.Errorf("refusing unsafe process session %d", leader)
	}
	return signalSessionGroups(leader, sig, processTable, syscall.Kill)
}

func signalSessionGroups(leader int, sig syscall.Signal, list func(bool) ([]Info, error), kill func(int, syscall.Signal) error) (bool, error) {
	processes, err := list(true)
	if err != nil {
		return false, err
	}
	groups := liveSessionGroups(processes, leader)
	var signalErr error
	var denied []int
	sentLeader := false
	for group := range groups {
		err := kill(-group, sig)
		switch {
		case err == nil:
			sentLeader = sentLeader || group == leader
		case errors.Is(err, syscall.ESRCH):
		case errors.Is(err, syscall.EPERM):
			denied = append(denied, group)
		default:
			signalErr = errors.Join(signalErr, err)
		}
	}
	if len(denied) == 0 {
		return sentLeader, signalErr
	}

	// safety: an exited group can reject a signal while other groups remain live.
	processes, err = list(true)
	if err != nil {
		return sentLeader, errors.Join(signalErr, syscall.EPERM, err)
	}
	live := liveSessionGroups(processes, leader)
	for _, group := range denied {
		if _, ok := live[group]; ok {
			return sentLeader, errors.Join(signalErr, syscall.EPERM)
		}
	}
	return sentLeader, signalErr
}

func liveSessionGroups(processes []Info, leader int) map[int]struct{} {
	groups := make(map[int]struct{})
	for _, process := range processes {
		if process.Session == leader && process.Group > 1 && !process.Terminated() {
			groups[process.Group] = struct{}{}
		}
	}
	return groups
}

func descendantsEmptyInTable(processes []Info, leader int, session bool) bool {
	for _, process := range processes {
		owner := process.Group
		if session {
			owner = process.Session
		}
		if owner == leader && process.PID != leader && !process.Terminated() {
			return false
		}
	}
	return true
}

func killLiveLeader(pid int) (bool, error) {
	exited, err := leaderExitedNow(pid)
	if err != nil || exited {
		return false, err
	}
	// safety: an external kill between the non-reaping check and our signal is indistinguishable during shutdown.
	err = syscall.Kill(pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return err == nil, err
}
