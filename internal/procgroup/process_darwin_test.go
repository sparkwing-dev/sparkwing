//go:build darwin

package procgroup

import (
	"context"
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
	darwinProcessListing = func() ([]unix.KinfoProc, error) { return nil, errors.New("sysctl refused") }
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

func TestEmptyKernelListingFallsBack(t *testing.T) {
	originalListing := darwinProcessListing
	originalLog := nativeFallbackLog
	t.Cleanup(func() {
		darwinProcessListing = originalListing
		nativeFallbackLog = originalLog
		nativeFallbackOnce = sync.Once{}
	})
	nativeFallbackOnce = sync.Once{}
	darwinProcessListing = func() ([]unix.KinfoProc, error) { return nil, nil }
	nativeFallbackLog = func(error) {}

	if _, ok := nativeProcessTable(true); ok {
		t.Fatal("an empty kernel listing was accepted as the process table")
	}
}

func TestNativeSessionListingKeepsAProcessThatExitedAfterTheSnapshot(t *testing.T) {
	child := exec.CommandContext(t.Context(), "/bin/sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	snapshot, err := darwinSessionProcess("kern.proc.pid", pid)
	if killErr := child.Process.Kill(); killErr != nil {
		t.Error(killErr)
	}
	_ = child.Wait()
	if err != nil {
		t.Fatal(err)
	}

	original := darwinProcessListing
	t.Cleanup(func() { darwinProcessListing = original })
	darwinProcessListing = func() ([]unix.KinfoProc, error) { return snapshot, nil }
	processes, ok := nativeProcessTable(true)
	if !ok {
		t.Fatal("kernel snapshot did not decode")
	}
	if len(processes) != 1 || processes[0].PID != pid || !processes[0].Exiting || processes[0].Session != 0 {
		t.Fatalf("session listing = %+v, want only process %d, exiting in an unknown session", processes, pid)
	}
}

func TestSessionStaysOccupiedWhenAMemberForksAndExitsDuringAListing(t *testing.T) {
	const forkThenExit = `exec 3<&0; (read go <&3; sleep 60 & echo forked) & echo started; wait $!; echo gone; read hold`
	for _, tc := range []struct{ name, script string }{
		{"in the session leader's group", forkThenExit},
		{"in its own group", "set -m; " + forkThenExit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leader := exec.CommandContext(t.Context(), "/bin/sh", "-c", tc.script)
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
			var started, forked, gone string
			if _, err := fmt.Fscan(output, &started); err != nil {
				t.Fatal(err)
			}

			original := darwinProcessListing
			t.Cleanup(func() { darwinProcessListing = original })
			listings := 0
			darwinProcessListing = func() ([]unix.KinfoProc, error) {
				snapshot, err := original()
				if listings++; listings > 1 || err != nil {
					return snapshot, err
				}
				// safety: the leader reaps the member before it reports it gone, so getsid runs after the exit.
				if _, err := io.WriteString(input, "go\n"); err != nil {
					return nil, err
				}
				_, err = fmt.Fscan(output, &forked, &gone)
				return snapshot, err
			}
			empty, err := descendantsEmpty(&sessionCleanup{ids: []int{session.ID()}}, session.ID(), true, true)
			if err != nil {
				t.Fatal(err)
			}
			if gone != "gone" {
				t.Fatalf("member reported %q then %q, want it gone during the first listing", forked, gone)
			}
			if empty {
				t.Fatalf("session reported empty after %d listings while a process forked during the first one is alive", listings)
			}
		})
	}
}

func startDescendant(t *testing.T, script string) (*Group, io.Reader, unix.KinfoProc) {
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
	running, err := darwinSessionProcess("kern.proc.pid", pid)
	if err != nil || len(running) != 1 {
		t.Fatalf("running descendant = %+v, %v", running, err)
	}
	return session, output, running[0]
}

func startExitingDescendant(t *testing.T, script string, released func() bool) (*Group, unix.KinfoProc) {
	t.Helper()
	session, output, descendant := startDescendant(t, script)
	if err := syscall.Kill(int(descendant.Proc.P_pid), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// safety: only the descendant holds this pipe, so its end means the exit has begun.
	if _, err := io.Copy(io.Discard, output); err != nil {
		t.Fatal(err)
	}

	original := darwinProcessListing
	t.Cleanup(func() { darwinProcessListing = original })
	// safety: getsid refuses the departed descendant while its captured row still reads as
	// running, which is how the kernel shows a process that is releasing its files.
	darwinProcessListing = func() ([]unix.KinfoProc, error) {
		listing, err := darwinSessionProcess("kern.proc.pid", session.ID())
		if err != nil || released() {
			return listing, err
		}
		return append(listing, descendant), nil
	}
	return session, descendant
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
			const exitTime = unknownExitLimit / 2
			var released atomic.Bool
			session, descendant := startExitingDescendant(t, tc.script, released.Load)
			if own := int(descendant.Eproc.Pgid) != session.ID(); own != tc.ownGroup {
				t.Fatalf("descendant in its own group = %t, want %t", own, tc.ownGroup)
			}
			synctest.Test(t, func(t *testing.T) {
				defer time.AfterFunc(exitTime, func() { released.Store(true) }).Stop()
				start := time.Now()
				err := session.waitDescendantsEmpty(t.Context(), &sessionCleanup{ids: []int{session.ID()}})
				if took := time.Since(start); err != nil || took < exitTime {
					t.Fatalf("wait ended with %v after %s, want success once the exit finished at %s", err, took, exitTime)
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

func TestSessionListingTakesAnExitingSessionFromALiveGroupMember(t *testing.T) {
	session, descendant := startExitingDescendant(t, "sleep 60 & echo $!; exec >&-; read hold", func() bool { return false })
	processes, err := ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(processes, func(process Info) bool { return process.PID == int(descendant.Proc.P_pid) })
	if i == -1 || !processes[i].Exiting || processes[i].Session != session.ID() {
		t.Fatalf("exiting descendant at %d of %d, want it listed in session %d", i, len(processes), session.ID())
	}
}

func TestCleanupWaitsForAKilledDescendantInItsOwnGroupUntilItsExitFinishes(t *testing.T) {
	const exitTime = 600 * time.Millisecond
	const grace = 5 * time.Second
	exited := func(session *Group) SessionIdentity {
		<-session.LeaderExited()
		return SessionIdentity{LeaderPID: session.ID(), SessionID: session.ID(), BirthToken: "exited"}
	}
	for _, tc := range []struct {
		name, script string
		leaderStays  bool
		cleanup      func(context.Context, *Group) error
	}{
		{"KillSession", "set -m; sleep 60 & echo $!", false, func(_ context.Context, session *Group) error {
			return KillSession(exited(session))
		}},
		{"TerminateSession", "set -m; sleep 60 & echo $!", false, func(_ context.Context, session *Group) error {
			return TerminateSession(exited(session))
		}},
		{"Finish", "set -m; sleep 60 & echo $!", false, func(ctx context.Context, session *Group) error {
			return session.Finish(ctx, grace)
		}},
		{"Terminate", "set -m; sleep 60 & echo $!; read hold", true, func(ctx context.Context, session *Group) error {
			if err := session.Terminate(ctx, grace); errors.Is(err, ErrCleanup) {
				return err
			}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, output, descendant := startDescendant(t, tc.script)
			if int(descendant.Eproc.Pgid) == session.ID() {
				t.Fatal("descendant shares the session leader's group, want its own")
			}
			released := make(chan struct{})
			original := darwinProcessListing
			t.Cleanup(func() { darwinProcessListing = original })
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				defer time.AfterFunc(exitTime, func() { close(released) }).Stop()
				darwinProcessListing = func() ([]unix.KinfoProc, error) {
					listing, err := darwinSessionProcess("kern.proc.pid", session.ID())
					if err != nil {
						return nil, err
					}
					// safety: a leader that stays ends at the cleanup's signal, and the fake clock moves only
					// once the cleanup waits after it. Only the descendant still holds the pipe by then, so
					// the pipe's end means its exit has begun.
					if tc.leaderStays && session.leaderHasExited() || time.Since(start) > 0 {
						if _, err := io.Copy(io.Discard, output); err != nil {
							return nil, err
						}
					}
					select {
					case <-released:
						return listing, nil
					default:
						return append(listing, descendant), nil
					}
				}
				err := tc.cleanup(t.Context(), session)
				if took := time.Since(start); took < exitTime || took >= grace {
					t.Errorf("cleanup ended after %s, want it to end once the exit finished at %s", took, exitTime)
				}
				if err != nil {
					t.Errorf("cleanup = %v, want success", err)
				}
			})
		})
	}
}
