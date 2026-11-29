//go:build !windows

package procgroup

import (
	"errors"
	"syscall"
	"testing"
)

func TestSessionSignalContinuesAfterPermissionDenied(t *testing.T) {
	t.Parallel()
	const leader, descendant, zombie = 81, 93, 107
	liveLeader := Info{PID: leader, Group: leader, Session: leader, State: "R"}
	liveDescendant := Info{PID: descendant, Group: descendant, Session: leader, State: "R"}
	zombieGroup := Info{PID: zombie, Group: zombie, Session: leader, State: "Z"}
	exitedLeader := liveLeader
	exitedLeader.State = "Z"
	listErr := errors.New("process list unavailable")
	for _, tc := range []struct {
		name    string
		leader  Info
		listErr error
		want    error
	}{
		{name: "denied group exited", leader: exitedLeader},
		{name: "denied group still live", leader: liveLeader, want: syscall.EPERM},
		{name: "inspection failed", listErr: listErr, want: syscall.EPERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			sent := make(map[int]int)
			sentLeader, err := signalSessionGroups(leader, syscall.SIGKILL, func(bool) ([]Info, error) {
				calls++
				if calls == 1 {
					return []Info{liveLeader, liveDescendant, zombieGroup}, nil
				}
				return []Info{tc.leader, liveDescendant, zombieGroup}, tc.listErr
			}, func(pid int, sig syscall.Signal) error {
				sent[pid]++
				if sig != syscall.SIGKILL {
					t.Fatalf("signal = %d, want SIGKILL", sig)
				}
				if pid == -leader {
					return syscall.EPERM
				}
				return nil
			})

			if sentLeader || calls != 2 || len(sent) != 2 || sent[-leader] != 1 || sent[-descendant] != 1 {
				t.Fatalf("sent leader=%t, process tables=%d, group signals=%v", sentLeader, calls, sent)
			}
			if !errors.Is(err, tc.want) || tc.listErr != nil && !errors.Is(err, tc.listErr) {
				t.Fatalf("error = %v, want %v and %v", err, tc.want, tc.listErr)
			}
		})
	}
}
