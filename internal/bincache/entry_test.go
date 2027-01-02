package bincache

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedEntry(t *testing.T, root, name, body string, modTime time.Time) {
	t.Helper()
	dir := entryDir(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, executableName), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func holdLock(t *testing.T, path string) {
	t.Helper()
	file, acquired, err := tryLockPath(path)
	if err != nil || !acquired {
		t.Fatalf("lock %s = (%t, %v)", path, acquired, err)
	}
	t.Cleanup(func() {
		if err := errors.Join(cacheUnlock(file), file.Close()); err != nil {
			t.Error(err)
		}
	})
}

func assertEntry(t *testing.T, root, name string, present bool) {
	t.Helper()
	_, err := os.Stat(entryDir(root, name))
	if present && err != nil || !present && !os.IsNotExist(err) {
		t.Fatalf("entry %s present=%t: %v", name, present, err)
	}
}

func TestPruneSkipsActiveHolderAndReclaimsAnotherEntry(t *testing.T) {
	root := t.TempDir()
	seedEntry(t, root, "old", "old", time.Unix(1, 0))
	seedEntry(t, root, "newer", "newer", time.Unix(2, 0))
	holdLock(t, leaseLockPath(root, "old"))

	result, err := Prune(context.Background(), PruneOptions{Root: root, RemoveBytes: 1, MaxEntries: 2})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if result.ActiveSkippedEntries != 1 || result.ReclaimedEntries != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	assertEntry(t, root, "old", true)
	assertEntry(t, root, "newer", false)
}

func TestPruneIsBoundedAndUsesStableOldestOrder(t *testing.T) {
	root := t.TempDir()
	stamp := time.Unix(1, 0)
	seedEntry(t, root, "first", "1", stamp)
	seedEntry(t, root, "second", "22", stamp)
	seedEntry(t, root, "third", "333", stamp)

	result, err := Prune(context.Background(), PruneOptions{Root: root, RemoveBytes: math.MaxInt64, MaxEntries: 1})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if result.ExaminedEntries != 1 || result.ReclaimedEntries != 1 || result.ObservedBytes != 1 {
		t.Fatalf("unexpected bounded accounting: %+v", result)
	}
	if !result.WorkBoundExhausted || result.GoalSatisfied {
		t.Fatalf("bounded miss must be exhausted without satisfying goal: %+v", result)
	}
	assertEntry(t, root, "first", false)
	assertEntry(t, root, "second", true)
	assertEntry(t, root, "third", true)
}

func TestPruneRemainsHealthyAfterRemovingAnEntry(t *testing.T) {
	root := t.TempDir()
	seedEntry(t, root, "only", "remove", time.Unix(1, 0))

	first, err := Prune(context.Background(), PruneOptions{Root: root, RemoveBytes: 1, MaxEntries: 1})
	if err != nil || first.ReclaimedEntries != 1 {
		t.Fatalf("first Prune = (%+v, %v)", first, err)
	}
	second, err := Prune(context.Background(), PruneOptions{Root: root, RemoveBytes: 1, MaxEntries: 1})
	if err != nil {
		t.Fatalf("second Prune: %v", err)
	}
	if second.ReclaimedEntries != 0 || second.WorkBoundExhausted {
		t.Fatalf("second Prune = %+v", second)
	}
}

func TestCacheCandidateDiscoveryHonorsWorkAndCancellationBounds(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"first", "second", "third"} {
		seedEntry(t, root, name, name, time.Unix(1, 0))
	}

	candidates, _, err := cacheCandidatesBounded(context.Background(), root, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) > 2 {
		t.Fatalf("candidate count = %d, want <= 2", len(candidates))
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := cacheCandidatesBounded(canceled, root, 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled discovery error = %v", err)
	}
}

func TestPruneRejectsInvalidBounds(t *testing.T) {
	root := t.TempDir()
	for _, opts := range []PruneOptions{
		{Root: root, RemoveBytes: 0, MaxEntries: 1},
		{Root: root, RemoveBytes: 1, MaxEntries: 0},
	} {
		if _, err := Prune(context.Background(), opts); err == nil || errors.Is(err, context.Canceled) {
			t.Errorf("Prune(%+v) error = %v", opts, err)
		}
	}
}

func TestPruneAttemptsEveryCandidateAndJoinsRemovalFailures(t *testing.T) {
	root := t.TempDir()
	seedEntry(t, root, "first", "first", time.Unix(1, 0))
	seedEntry(t, root, "second", "second", time.Unix(2, 0))

	originalRemove := removeCacheEntry
	t.Cleanup(func() { removeCacheEntry = originalRemove })
	var attempted []string
	removeCacheEntry = func(path string) error {
		attempted = append(attempted, filepath.Base(path))
		return errors.New("remove-" + filepath.Base(path))
	}

	result, err := Prune(context.Background(), PruneOptions{Root: root, RemoveBytes: 100, MaxEntries: 2})
	if err == nil {
		t.Fatal("Prune succeeded despite persistent removal failures")
	}
	if strings.Join(attempted, ",") != "first,second" {
		t.Fatalf("removal attempts = %v", attempted)
	}
	for _, diagnostic := range []string{"remove-first", "remove-second"} {
		if !strings.Contains(err.Error(), diagnostic) {
			t.Errorf("Prune error %q lacks %q", err, diagnostic)
		}
	}
	if result.ObservedBytes != 11 || result.LogicalRemovedBytes != 0 || result.ReclaimedEntries != 0 {
		t.Fatalf("failed removal accounting: %+v", result)
	}
}

func TestStatusMeasuresCurrentCacheLiveness(t *testing.T) {
	cacheRoot := t.TempDir()
	root := filepath.Join(cacheRoot, pipelineCacheSchema)
	seedEntry(t, root, "active", "old", time.Unix(1, 0))
	seedEntry(t, root, "idle", "newer", time.Unix(2, 0))
	holdLock(t, leaseLockPath(root, "active"))

	status, err := Status(context.Background(), root)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.ObservedBytes != 8 || status.EntryCount != 2 || status.ActiveEntries != 1 || status.ActiveBytes != 3 {
		t.Fatalf("managed status: %+v", status)
	}
}

func TestPruneOnlyCurrentCacheLayout(t *testing.T) {
	cacheRoot := t.TempDir()
	root := filepath.Join(cacheRoot, pipelineCacheSchema)
	seedEntry(t, root, "current", "current", time.Unix(1, 0))
	paths := []string{
		filepath.Join(cacheRoot, "outside", executableName),
		filepath.Join(root, "other", "outside", executableName),
	}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("outside current layout"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := Prune(t.Context(), PruneOptions{Root: root, ReclaimEntries: 3, MaxEntries: 3})
	if err != nil {
		t.Fatal(err)
	}
	if result.ReclaimedEntries != 1 || result.ExaminedEntries != 1 || result.ObservedBytes != int64(len("current")) {
		t.Fatalf("prune = %+v", result)
	}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil || string(body) != "outside current layout" {
			t.Fatalf("outside layout %s = %q, %v", path, body, err)
		}
	}
}
