package cachecontrol

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func seedEntry(t *testing.T, body string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("SPARKWING_HOME"), "cache", "pipelines", "v1", "entries", "one")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "pipelines"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestMeasureReportsManagedBytes(t *testing.T) {
	t.Setenv("SPARKWING_HOME", t.TempDir())
	seedEntry(t, "active")

	status, err := Measure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.ObservedBytes != 6 || status.EntryCount != 1 {
		t.Fatalf("status = %#v", status)
	}
}

func TestPruneReclaimsWithinCallerBounds(t *testing.T) {
	t.Setenv("SPARKWING_HOME", t.TempDir())
	seedEntry(t, "remove")

	result, err := Prune(context.Background(), PruneOptions{RemoveBytes: 1, MaxEntries: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.ReclaimedEntries != 1 {
		t.Fatalf("result = %#v", result)
	}
}

func TestPruneResultJSONNamesAccountingAndSkips(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(PruneResult{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"logical_removed_bytes",
		"active_skipped_entries",
		"busy_skipped_entries",
		"work_bound_exhausted",
	} {
		if _, ok := fields[name]; !ok {
			t.Errorf("PruneResult JSON is missing %q: %s", name, raw)
		}
	}
	for _, obsolete := range []string{"removed_bytes", "reclaimed_bytes", "active_entries", "busy_entries", "exhausted"} {
		if _, ok := fields[obsolete]; ok {
			t.Errorf("PruneResult JSON retains ambiguous field %q: %s", obsolete, raw)
		}
	}
}

func TestPruneResultGoNamesAccountingAndWork(t *testing.T) {
	t.Parallel()

	typ := reflect.TypeOf(PruneResult{})
	for _, name := range []string{
		"ObservedBytes",
		"LogicalRemovedBytes",
		"ExaminedEntries",
		"ReclaimedEntries",
		"ActiveSkippedEntries",
		"BusySkippedEntries",
		"PruneBusy",
		"GoalSatisfied",
		"WorkBoundExhausted",
	} {
		if _, ok := typ.FieldByName(name); !ok {
			t.Errorf("PruneResult is missing %s", name)
		}
	}
	for _, obsolete := range []string{"RemovedBytes", "ReclaimedBytes", "Examined", "Reclaimed", "Active", "Busy", "Exhausted"} {
		if _, ok := typ.FieldByName(obsolete); ok {
			t.Errorf("PruneResult retains ambiguous field %s", obsolete)
		}
	}
}
