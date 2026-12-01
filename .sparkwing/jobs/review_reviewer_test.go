package jobs

import (
	"runtime"
	"strings"
	"testing"
)

func TestReviewerCommandRedactsCredentialBeforeReturningOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	token := "fixture-oauth-credential"
	stdout, err := runWithStdin(t.Context(), t.TempDir(), "", nil, token, "sh", "-c",
		`printf '%s' "$CLAUDE_CODE_OAUTH_TOKEN"`)
	if err != nil || string(stdout) != "[REDACTED]" {
		t.Fatalf("reviewer output was not redacted (error: %v)", err)
	}
	_, err = runWithStdin(t.Context(), t.TempDir(), "", nil, token, "sh", "-c",
		`printf '%0798d%s' 0 "$CLAUDE_CODE_OAUTH_TOKEN" >&2; exit 1`)
	if err == nil || strings.Contains(err.Error(), token[:2]) || !strings.Contains(err.Error(), "[R") {
		t.Fatal("reviewer diagnostic was not redacted before clipping")
	}
}
