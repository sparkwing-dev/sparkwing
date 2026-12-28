package testenv_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
)

type recorder struct {
	outcome string
	message string
}

func (*recorder) Helper() {}

func (r *recorder) Skip(args ...any) { r.end("skipped", args) }

func (r *recorder) Fatal(args ...any) { r.end("failed", args) }

func (r *recorder) end(outcome string, args []any) {
	r.outcome, r.message = outcome, fmt.Sprint(args...)
	runtime.Goexit()
}

func record(check func(testenv.T)) recorder {
	r := recorder{outcome: "ran"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		check(&r)
	}()
	<-done
	return r
}

func TestMissingRequirements(t *testing.T) {
	bin := t.TempDir()
	name := "present-tool"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	present := filepath.Join(bin, name)
	// #nosec G306 -- the lookup under test finds only executable files
	if err := os.WriteFile(present, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	tool := func(name string) func(testenv.T) {
		return func(t testenv.T) {
			if path := testenv.Tool(t, name); path != present {
				t.Fatal("path = ", path)
			}
		}
	}
	daemon := func(t testenv.T) { testenv.Unavailable(t, "daemon not reachable") }
	postgres := func(t testenv.T) { testenv.NoPostgres(t, "no server") }
	for _, test := range []struct {
		name            string
		tools, postgres string
		check           func(testenv.T)
		outcome         string
		message         []string
	}{
		{name: "tool present", check: tool("present-tool"), outcome: "ran"},
		{name: "tool present and required", tools: "1", check: tool("present-tool"), outcome: "ran"},
		{name: "tool absent", check: tool("absent-tool"), outcome: "skipped", message: []string{"absent-tool"}},
		{
			name: "tool absent and required", tools: "1", check: tool("absent-tool"), outcome: "failed",
			message: []string{"SPARKWING_REQUIRE_TOOLS", "absent-tool", "install it"},
		},
		{name: "tool absent with only Postgres required", postgres: "1", check: tool("absent-tool"), outcome: "skipped"},
		{name: "service absent", check: daemon, outcome: "skipped", message: []string{"daemon not reachable"}},
		{
			name: "service absent and required", tools: "1", check: daemon, outcome: "failed",
			message: []string{"SPARKWING_REQUIRE_TOOLS", "daemon not reachable"},
		},
		{name: "Postgres absent with only tools required", tools: "1", check: postgres, outcome: "skipped"},
		{
			name: "Postgres absent and required", postgres: "1", check: postgres, outcome: "failed",
			message: []string{"SPARKWING_REQUIRE_PG", "no server"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("PATH", bin)
			t.Setenv("SPARKWING_REQUIRE_TOOLS", test.tools)
			t.Setenv("SPARKWING_REQUIRE_PG", test.postgres)
			got := record(test.check)
			if got.outcome != test.outcome {
				t.Fatalf("outcome = %s (%s), want %s", got.outcome, got.message, test.outcome)
			}
			for _, want := range test.message {
				if !strings.Contains(got.message, want) {
					t.Errorf("message %q lacks %q", got.message, want)
				}
			}
		})
	}
}
