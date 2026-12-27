package userconfig

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockProjectStopsWaitingWhenTheContextEnds(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := t.TempDir()
	unlock, err := LockProject(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := LockProject(ended, root); !errors.Is(err, context.Canceled) {
		t.Errorf("LockProject on a held project = %v, want the context's error", err)
	}
}

func TestLockProjectLetsTheEditRunWhereItCannotLockAndSaysSoOnce(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	absent := filepath.Join(t.TempDir(), "absent")
	captured, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = captured
	defer func() { os.Stderr = original }()

	for range 2 {
		unlock, err := LockProject(context.Background(), absent)
		if err != nil {
			t.Fatalf("LockProject = %v, want the edit to go on unlocked", err)
		}
		unlock()
	}

	body, err := os.ReadFile(captured.Name())
	if err != nil {
		t.Fatal(err)
	}
	if err := captured.Close(); err != nil {
		t.Fatal(err)
	}
	if warnings := strings.Count(string(body), "cannot lock "+absent); warnings != 1 {
		t.Errorf("stderr warned %d times, want once:\n%s", warnings, body)
	}
}
