package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
)

func TestFollowUpCommandsUseInvokedName(t *testing.T) {
	if os.Getenv("SPARKWING_TEST_FOLLOW_UP_COMMANDS") == "1" {
		printFollowUpCommands(t)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	alias := "Wing_2.0-local"
	if runtime.GOOS == "windows" {
		alias += ".EXE"
	}
	type nameCase struct{ label, argv0, want string }
	cases := []nameCase{
		{"alias", filepath.Join("with space", alias), "Wing_2.0-local"},
		{"64 characters", strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{"default", "sparkwing", "sparkwing"},
		{"go test", "sparkwing.test", "sparkwing"},
		{"mixed case go test", "build.TeSt", "sparkwing"},
		{"go test exe", "build.TeSt.ExE", "sparkwing"},
		{"empty", "", "sparkwing"},
		{"leading dash", "-wing", "sparkwing"},
		{"double dash", "--", "sparkwing"},
		{"leading dot", ".wing", "sparkwing"},
		{"parent directory", "..", "sparkwing"},
		{"overlong", strings.Repeat("a", 65), "sparkwing"},
		{"shell substitution", "$(id)", "sparkwing"},
		{"space", "my wing", "sparkwing"},
		{"newline", "bad\nwing", "sparkwing"},
		{"escape", "bad\x1b[31m", "sparkwing"},
		{"semicolon", "bad;wing", "sparkwing"},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, nameCase{"windows path on unix", `C:\bin\wing.exe`, "sparkwing"})
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestFollowUpCommandsUseInvokedName$")
			cmd.Args[0] = tc.argv0
			cmd.Env = append(os.Environ(), "SPARKWING_TEST_FOLLOW_UP_COMMANDS=1")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("render follow-up commands: %v\n%s", err, out)
			}
			for _, want := range []string{
				`"status_command":"%s runs status --run run"`,
				`"logs_command":"%s runs logs --run run"`,
				"Show the failed job's log:  %s runs logs --run 2",
				"Retry the run:              %s runs retry --all-jobs --run 2",
				"with `%s pipeline plan --pipeline ship`",
				"follow: %s runs logs --run scheduled --follow",
				"read retained logs with %s runs logs --run attached",
				"Recover with:\n  %s runs cancel --run run-holder",
				`"recovery":"%s runs cancel --run run-holder"`,
			} {
				if want := fmt.Sprintf(want, tc.want); !bytes.Contains(out, []byte(want)) {
					t.Errorf("missing %q", want)
				}
			}
			if tc.want != "sparkwing" && bytes.Contains(out, []byte("sparkwing runs")) {
				t.Errorf("rendered default name under alias:\n%s", out)
			}
		})
	}
}

func printFollowUpCommands(t *testing.T) {
	t.Helper()
	if err := emitLocalRunEvent(os.Stdout, "json", "run_finish", "run", "ship", "failed"); err != nil {
		t.Fatal(err)
	}
	if err := writeFailureBlock(os.Stdout, failedShipDetail(), "", ""); err != nil {
		t.Fatal(err)
	}
	detail := controllerwire.RunDetail{Status: "failed", Failure: "could not plan"}
	detail.Inputs.Pipeline = "ship"
	fmt.Println(planFailureHint(detail))
	if err := renderScheduleRecord(os.Stdout, controllerwire.ScheduleRun{RunID: "scheduled"}, "", "pretty"); err != nil {
		t.Fatal(err)
	}
	_, err := observeHereRun(hereObservationContext(t), "attached", hereObservation{
		host: func(context.Context) (nodehost.RunCompletion, error) {
			return nodehost.RunCompletion{Outcome: "success"}, nil
		},
		follow: func(context.Context) error { return io.ErrUnexpectedEOF },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	queue := sampleQueueState()
	queue.Holders[0].Stalled = true
	queue.Holders[0].Recovery = "sparkwing runs cancel --run run-holder"
	fmt.Print(renderQueueTo(t, queue, "pretty"))
	fmt.Println(renderQueueTo(t, queue, "json"))
	if !strings.HasPrefix(queue.Holders[0].Recovery, "sparkwing ") {
		t.Fatal("CLI rendering mutated the daemon snapshot")
	}
}
