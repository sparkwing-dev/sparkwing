//go:build !windows

package sessionledger

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSweepEndsWhatItCanReadAndReportsTheRecordItCannot(t *testing.T) {
	probe := &fakeProbe{}
	dir := filepath.Join(t.TempDir(), "sessions")
	l := OpenWithProbe(dir, probe)
	record(t, l, "run-1", "build", 1000)
	unreadable := filepath.Join(dir, "run-1", "build", "0-unreadable.json")
	if err := os.Symlink(unreadable, unreadable); err != nil {
		t.Fatal(err)
	}

	outcomes, err := l.Sweep(t.Context(), SweepOptions{})

	if len(outcomes) != 1 || outcomes[0].Verdict != verdictReaped || len(probe.terminated) != 1 {
		t.Errorf("outcomes = %+v, want the readable record's session ended", outcomes)
	}
	if !errors.Is(err, syscall.ELOOP) || !strings.Contains(err.Error(), unreadable) {
		t.Fatalf("Sweep = %v, want the unreadable record reported", err)
	}
}
