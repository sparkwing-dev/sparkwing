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
	dir := filepath.Join(t.TempDir(), ".sparkwing")
	project, err := LockProject(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer project.Unlock()
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := LockProject(ended, dir); !errors.Is(err, context.Canceled) {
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
		project, err := LockProject(context.Background(), filepath.Join(absent, ".sparkwing"))
		if err != nil {
			t.Fatalf("LockProject = %v, want the edit to go on unlocked", err)
		}
		project.Unlock()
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

func TestAProjectNobodyLockedCannotBeEdited(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Dir on a LockedProject that LockProject did not make returned, want a panic")
		}
	}()
	_ = new(LockedProject).Dir()
}
