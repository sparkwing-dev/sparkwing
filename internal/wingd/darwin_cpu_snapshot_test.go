//go:build darwin

package wingd

import (
	"os"
	"testing"
)

func TestDarwinProcessSnapshotUsesTheKernelProcessBirth(t *testing.T) {
	pid := os.Getpid()
	birth, err := admissionProcessBirth(pid)
	if err != nil {
		t.Fatal(err)
	}
	roots := []OwnedRoot{{PID: pid, Births: map[int]string{pid: birth}}}
	rows, ok := darwinProcessCPUSnapshot(roots)
	if !ok || rows[pid].owner != pid || rows[pid].cpuSeconds <= 0 || rows[pid].birth.IsZero() {
		t.Fatalf("self CPU = %+v", rows[pid])
	}
	roots[0].Births[pid] = "different incarnation"
	rows, ok = darwinProcessCPUSnapshot(roots)
	if !ok || rows[pid].owner == pid {
		t.Fatalf("reused root supplied CPU: %+v", rows[pid])
	}
}
