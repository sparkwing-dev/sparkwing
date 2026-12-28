package sessionledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSweepEndsSessionsOfJobsWithLongNames(t *testing.T) {
	for _, node := range []string{"build", strings.Repeat("a", 300), strings.Repeat("b", 5000)} {
		t.Run(node[:5], func(t *testing.T) {
			probe := &fakeProbe{}
			l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), probe)
			record(t, l, "run-1", node, 4242)
			outcomes, err := l.Sweep(t.Context(), SweepOptions{})
			if err != nil || len(outcomes) != 1 || outcomes[0].Node != node || outcomes[0].Verdict != verdictReaped || len(probe.terminated) != 1 {
				t.Fatalf("sweep = %+v, terminated = %+v: %v", outcomes, probe.terminated, err)
			}
			if left, err := l.List(); err != nil || len(left) != 0 {
				t.Fatalf("records left = %+v: %v", left, err)
			}
		})
	}
}

// A session outlives the release that recorded it, and an earlier release named the job's directory differently.
func TestSweepEndsSessionsRecordedUnderAnotherDirectoryName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	probe := &fakeProbe{}
	l := OpenWithProbe(dir, probe)
	old := filepath.Join(dir, "run-1", "Build_linux")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Record{Run: "run-1", Node: "Build/linux", OwnerPID: 4242, OwnerBirth: "b", Handle: Handle{Kind: "session", LeaderPID: 4342, SessionID: 4342, LeaderBirth: "lb"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "4242-4342.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	record(t, l, "run-1", "Build/linux", 4243)
	outcomes, err := l.Sweep(t.Context(), SweepOptions{})
	if err != nil || len(outcomes) != 2 || outcomes[0].Verdict != verdictReaped || outcomes[1].Verdict != verdictReaped || len(probe.terminated) != 2 {
		t.Fatalf("sweep = %+v, terminated = %+v: %v", outcomes, probe.terminated, err)
	}
	if left, err := l.List(); err != nil || len(left) != 0 {
		t.Fatalf("records left = %+v: %v", left, err)
	}
}
