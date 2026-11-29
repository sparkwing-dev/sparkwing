//go:build darwin

package nodehost

import (
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCommandSessionCapturesExitedUnreapedChild(t *testing.T) {
	t.Parallel()
	fd, err := unix.Kqueue()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })

	cmd := exec.Command("/bin/cat")
	configureHostCommand(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})

	pid := cmd.Process.Pid
	watch := unix.Kevent_t{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD, Fflags: unix.NOTE_EXIT}
	if _, err := unix.Kevent(fd, []unix.Kevent_t{watch}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	event := make([]unix.Kevent_t, 1)
	timeout := unix.NsecToTimespec(int64(5 * time.Second))
	n, err := unix.Kevent(fd, nil, event, &timeout)
	if err != nil || n != 1 || event[0].Fflags&unix.NOTE_EXIT == 0 {
		t.Fatalf("waiting for child exit: events=%v, err=%v", event, err)
	}

	session := trackHostCommand(cmd, nil)
	if session.captureErr != nil || !session.captured {
		t.Fatalf("session capture failed: %v", session.captureErr)
	}
	if session.identity.LeaderPID != pid || session.identity.SessionID != pid || session.identity.BirthToken == "" {
		t.Fatalf("captured identity = %+v, want child %d with birth token", session.identity, pid)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := endCommandSessions([]*commandSession{session}); err != nil {
		t.Fatal(err)
	}
}
