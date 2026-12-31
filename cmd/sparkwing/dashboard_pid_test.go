package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOlderDashboardWarningReportsAFailedRead(t *testing.T) {
	home := t.TempDir()
	if got := olderDashboardWarning(home); got != "" {
		t.Fatalf("warning without a pid file = %q, want none", got)
	}
	path := filepath.Join(home, olderDashboardPIDFile)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	_, cause := os.ReadFile(path)
	if got, want := olderDashboardWarning(home), "could not check for a dashboard from Sparkwing v0.67 or earlier: "+cause.Error()+"; make the file readable, or delete it if no such dashboard runs"; got != want {
		t.Fatalf("warning = %q, want %q", got, want)
	}
}
