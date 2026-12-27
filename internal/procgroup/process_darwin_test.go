//go:build darwin

package procgroup

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

func TestNativeProcessTableMatchesTheIdentityLookup(t *testing.T) {
	processes, ok := nativeProcessTable(true)
	if !ok {
		t.Skip("kernel process listing unavailable")
	}
	self := os.Getpid()
	var mine Info
	for _, process := range processes {
		if process.PID == self {
			mine = process
			break
		}
	}
	if mine.PID != self {
		t.Fatalf("kernel listing of %d processes did not include this process (%d)", len(processes), self)
	}
	if mine.Birth == "" {
		t.Fatal("kernel listing carried no birth token, so a sweep still needs a second lookup")
	}
	if want := syscall.Getpgrp(); mine.Group != want {
		t.Fatalf("process group = %d, want %d", mine.Group, want)
	}

	sid, token, err := sessionIdentity(self)
	if err != nil {
		t.Fatalf("session identity: %v", err)
	}
	if token != mine.Birth {
		t.Fatalf("birth token from the listing = %q, from the lookup = %q", mine.Birth, token)
	}
	if mine.Session != sid {
		t.Fatalf("session from the listing = %d, from the lookup = %d", mine.Session, sid)
	}
}

func TestNativeProcessTableReportsTerminatedChildren(t *testing.T) {
	if got := darwinProcessState(5); !(Info{State: got}).Terminated() {
		t.Fatalf("zombie state = %q, want a state the terminated check accepts", got)
	}
	for _, live := range []int8{1, 2, 3, 4} {
		if got := darwinProcessState(live); (Info{State: got}).Terminated() {
			t.Fatalf("live state %d = %q, want a state the terminated check rejects", live, got)
		}
	}
}

func TestProcessTableFallsBackAudiblyWhenTheKernelListingFails(t *testing.T) {
	originalListing := darwinProcessListing
	originalLog := nativeFallbackLog
	t.Cleanup(func() {
		darwinProcessListing = originalListing
		nativeFallbackLog = originalLog
		nativeFallbackOnce = sync.Once{}
	})
	nativeFallbackOnce = sync.Once{}
	darwinProcessListing = func() ([]byte, error) { return nil, errors.New("sysctl refused") }
	reported := 0
	var reportedErr error
	nativeFallbackLog = func(err error) {
		reported++
		reportedErr = err
	}

	for i := 0; i < 3; i++ {
		processes, err := processTable(true)
		if err != nil {
			t.Fatalf("listing %d fell back but failed: %v", i, err)
		}
		if len(processes) == 0 {
			t.Fatalf("listing %d returned no processes; the ps fallback did not answer", i)
		}
		if processes[0].Birth != "" {
			t.Fatal("the ps fallback carried a birth token it cannot know")
		}
	}
	if reported != 1 {
		t.Fatalf("fallback reported %d times, want exactly one warning per process", reported)
	}
	if reportedErr == nil || !strings.Contains(reportedErr.Error(), "sysctl refused") {
		t.Fatalf("fallback warning carried %v, want the kernel failure", reportedErr)
	}
}

func TestNativeListingRereadsAProcessTableThatGrew(t *testing.T) {
	for _, tc := range []struct {
		name            string
		failures, reads int
		native          bool
	}{
		{"recovers on the last reread", maxGrownTableRereads, maxGrownTableRereads + 1, true},
		{"falls back after the last reread", maxGrownTableRereads + 1, maxGrownTableRereads + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := darwinProcessListing
			originalLog := nativeFallbackLog
			t.Cleanup(func() {
				darwinProcessListing = original
				nativeFallbackLog = originalLog
				nativeFallbackOnce = sync.Once{}
			})
			nativeFallbackOnce = sync.Once{}
			var reported error
			nativeFallbackLog = func(err error) { reported = err }
			reads := 0
			darwinProcessListing = func() ([]byte, error) {
				reads++
				if reads <= tc.failures {
					return nil, unix.ENOMEM
				}
				return original()
			}
			if _, ok := nativeProcessTable(true); ok != tc.native || reads != tc.reads {
				t.Fatalf("native listing ok = %t after %d reads, want %t after %d", ok, reads, tc.native, tc.reads)
			}
			if fellBack := errors.Is(reported, unix.ENOMEM); fellBack == tc.native {
				t.Fatalf("fallback warning = %v, want one only when the native listing gives up", reported)
			}
		})
	}
}

func TestShortKernelListingFallsBack(t *testing.T) {
	originalListing := darwinProcessListing
	originalLog := nativeFallbackLog
	t.Cleanup(func() {
		darwinProcessListing = originalListing
		nativeFallbackLog = originalLog
		nativeFallbackOnce = sync.Once{}
	})
	nativeFallbackOnce = sync.Once{}
	darwinProcessListing = func() ([]byte, error) { return []byte{1, 2, 3}, nil }
	nativeFallbackLog = func(error) {}

	if _, ok := nativeProcessTable(true); ok {
		t.Fatal("a truncated kernel listing was accepted as the process table")
	}
}

func TestNativeSessionListingDropsAProcessThatExitedAfterTheSnapshot(t *testing.T) {
	child := exec.CommandContext(t.Context(), "/bin/sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	listing, err := darwinProcessListing()
	pid := child.Process.Pid
	if killErr := child.Process.Kill(); killErr != nil {
		t.Error(killErr)
	}
	_ = child.Wait()
	if err != nil {
		t.Fatal(err)
	}

	original := darwinProcessListing
	t.Cleanup(func() { darwinProcessListing = original })
	darwinProcessListing = func() ([]byte, error) { return listing, nil }
	isChild := func(process Info) bool { return process.PID == pid }
	snapshot, ok := nativeProcessTable(false)
	if !ok || !slices.ContainsFunc(snapshot, isChild) {
		t.Fatal("captured process table did not contain the child")
	}
	processes, ok := nativeProcessTable(true)
	if !ok {
		t.Fatal("kernel snapshot did not decode")
	}
	if i := slices.IndexFunc(processes, isChild); i != -1 {
		t.Fatalf("session listing retained a process that exited after the snapshot: %+v", processes[i])
	}
}

func startExitingDescendant(t *testing.T, script string, released func() bool) (*Group, unix.KinfoProc) {
	t.Helper()
	leader := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
	input, err := leader.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := leader.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	session, err := StartSession(leader)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		terminateForTest(session)
	})
	var pid int
	if _, err := fmt.Fscan(output, &pid); err != nil {
		t.Fatal(err)
	}
	listing, err := darwinProcessListing()
	if err != nil {
		t.Fatal(err)
	}
	running, err := darwinSessionProcess("kern.proc.pid", pid)
	if err != nil || len(running) != 1 {
		t.Fatalf("running descendant = %+v, %v", running, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// safety: only the descendant holds this pipe, so its end means the exit has begun.
	if _, err := io.Copy(io.Discard, output); err != nil {
		t.Fatal(err)
	}

	originalListing, originalProcess := darwinProcessListing, darwinSessionProcess
	t.Cleanup(func() { darwinProcessListing, darwinSessionProcess = originalListing, originalProcess })
	darwinProcessListing = func() ([]byte, error) { return listing, nil }
	// safety: getsid refuses the departed descendant while this row still reads as
	// running, which is how the kernel shows a process that is releasing its files.
	darwinSessionProcess = func(name string, args ...int) ([]unix.KinfoProc, error) {
		if len(args) != 1 || args[0] != pid {
			return originalProcess(name, args...)
		}
		if released() {
			return nil, nil
		}
		return running, nil
	}
	return session, running[0]
}

func TestSessionWaitsForAProcessAlreadyExitingAtTheFirstListing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		script   string
		ownGroup bool
	}{
		{"in the session leader's group", "sleep 60 & echo $!", false},
		{"in its own group", "set -m; sleep 60 & echo $!", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const releasedAt = 3
			reads := 0
			session, descendant := startExitingDescendant(t, tc.script, func() bool {
				reads++
				return reads >= releasedAt
			})
			if own := int(descendant.Eproc.Pgid) != session.ID(); own != tc.ownGroup {
				t.Fatalf("descendant in its own group = %t, want %t", own, tc.ownGroup)
			}
			synctest.Test(t, func(t *testing.T) {
				if err := session.waitDescendantsEmpty(t.Context()); err != nil || reads != releasedAt {
					t.Fatalf("wait ended with %v after %d listings, want success at listing %d, when the exit has finished",
						err, reads, releasedAt)
				}
			})
		})
	}
}

func TestKillSessionWaitsLongestForAnExitInTheLeadersGroup(t *testing.T) {
	const never = time.Hour
	for _, tc := range []struct {
		name     string
		script   string
		exitTime time.Duration
		minimum  time.Duration
		maximum  time.Duration
		err      string
	}{
		{
			"in the session leader's group", "sleep 60 & echo $!", 600 * time.Millisecond,
			600 * time.Millisecond, 600*time.Millisecond + guardedSessionMaxPollInterval, "",
		},
		{
			"in the session leader's group past the deadline", "sleep 60 & echo $!", never,
			guardedSessionTerminateTimeout, guardedSessionTerminateTimeout, "remained live after kill",
		},
		{
			"in its own group", "set -m; sleep 60 & echo $!", 600 * time.Millisecond,
			unknownExitLimit, unknownExitLimit, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var released atomic.Bool
			session, _ := startExitingDescendant(t, tc.script, released.Load)
			<-session.LeaderExited()
			identity := SessionIdentity{LeaderPID: session.ID(), SessionID: session.ID(), BirthToken: "exited"}
			synctest.Test(t, func(t *testing.T) {
				defer time.AfterFunc(tc.exitTime, func() { released.Store(true) }).Stop()
				start := time.Now()
				err := KillSession(identity)
				if took := time.Since(start); took < tc.minimum || took > tc.maximum {
					t.Errorf("KillSession took %s, want %s to %s", took, tc.minimum, tc.maximum)
				}
				if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
					t.Errorf("KillSession = %v, want error %q", err, tc.err)
				}
			})
		})
	}
}

func TestNativeSessionListingTakesAnExitingSessionFromALiveGroupMember(t *testing.T) {
	session, descendant := startExitingDescendant(t, "sleep 60 & echo $!; exec >&-; read hold", func() bool { return false })
	processes, ok := nativeProcessTable(true)
	if !ok {
		t.Fatal("kernel snapshot did not decode")
	}
	i := slices.IndexFunc(processes, func(process Info) bool { return process.PID == int(descendant.Proc.P_pid) })
	if i == -1 || !processes[i].Exiting || processes[i].Session != session.ID() {
		t.Fatalf("exiting descendant at %d of %d, want it listed in session %d", i, len(processes), session.ID())
	}
}
