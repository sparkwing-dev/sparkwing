// Package testenv decides what a test does when its environment lacks
// something it needs: it skips, or fails where a lane requires the thing.
package testenv

import (
	"fmt"
	"os"
	"os/exec"
)

const (
	requireToolsEnv    = "SPARKWING_REQUIRE_TOOLS"
	requirePostgresEnv = "SPARKWING_REQUIRE_PG"
)

// T is the part of testing.TB this package uses.
type T interface {
	Helper()
	Skip(args ...any)
	Fatal(args ...any)
}

// Tool returns the path of the named executable on PATH. Without it the test
// skips, or fails when SPARKWING_REQUIRE_TOOLS is set.
func Tool(t T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		Unavailable(t, fmt.Sprintf("%s is not available (%v); install it and put it on PATH", name, err))
	}
	return path
}

// Unavailable skips a test that lacks an external tool, a tool feature or a
// service, or fails it when SPARKWING_REQUIRE_TOOLS is set. reason names what
// is missing and how to get it.
func Unavailable(t T, reason ...any) {
	t.Helper()
	skipUnless(t, requireToolsEnv, reason)
}

// NoPostgres skips a test that has no Postgres server, or fails it when
// SPARKWING_REQUIRE_PG is set. reason names what is missing.
func NoPostgres(t T, reason ...any) {
	t.Helper()
	skipUnless(t, requirePostgresEnv, reason)
}

func skipUnless(t T, required string, reason []any) {
	t.Helper()
	if os.Getenv(required) != "" {
		t.Fatal(append([]any{required + " is set, so this test cannot skip:"}, reason...)...)
	}
	t.Skip(reason...)
}
