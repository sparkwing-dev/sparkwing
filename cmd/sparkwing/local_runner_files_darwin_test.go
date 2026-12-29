package main

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

func TestLocalRunnerCommandRaisesItsJobsOpenFileLimit(t *testing.T) {
	var before syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &before); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &before); err != nil {
			t.Error(err)
		}
	})
	low := syscall.Rlimit{Cur: 1024, Max: before.Max}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Fatal(err)
	}
	if err := runLocalRunnerCommand(clisurface.Invocation{Flags: map[string][]string{"home": {testhome.TempDir(t)}, "instance": {"instance"}}}); err == nil {
		t.Fatal("a runner without a controller served")
	}
	output, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", "ulimit -n").Output()
	if err != nil || strings.TrimSpace(string(output)) != "4096" {
		t.Fatalf("a job's open file limit = %q, %v; want 4096", output, err)
	}
}
