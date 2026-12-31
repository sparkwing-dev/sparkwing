package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/wingd/journal"
)

func captureDaemonOutput(t *testing.T, run func() error) string {
	t.Helper()
	return captureDaemonStream(t, &os.Stdout, run)
}

func captureDaemonErrorOutput(t *testing.T, run func() error) string {
	t.Helper()
	return captureDaemonStream(t, &os.Stderr, run)
}

func captureDaemonStream(t *testing.T, stream **os.File, run func() error) string {
	t.Helper()
	// bug: A synchronous pipe capture blocks when output exceeds the native pipe capacity.
	file, err := os.CreateTemp(t.TempDir(), "daemon-output-*")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	old := *stream
	*stream = file
	defer func() { *stream = old }()
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestDaemonExplainAndEventsReadWithoutDaemon(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "wingd")
	for _, record := range []journal.Record{
		{Kind: "request", RunID: "run-1", Data: map[string]any{"resources": map[string]any{"cores": 1}, "class": "interactive", "priority": 0}},
		{Kind: "queued", RunID: "run-1", Data: map[string]any{"position": 1, "resource": "cores", "blocker": "run-0", "blocking_reason": "cores", "wait_ms": 0}},
		{Kind: "grant", RunID: "run-1", Data: map[string]any{"wait_ms": 350, "backfill": false}},
	} {
		if err := appendDaemonRecord(dir, record); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SPARKWING_HOME", home)
	plain := captureDaemonOutput(t, func() error { return runDaemonEventsArgs([]string{"--explain", "--run", "run-1", "-o", "plain"}) })
	if !strings.Contains(plain, "Queued behind run run-0: cores") || !strings.Contains(plain, "Admitted after 350ms") {
		t.Fatalf("timeline: %s", plain)
	}
	t.Setenv("SPARKWING_HOME", home)
	jsonExplain := captureDaemonOutput(t, func() error { return runDaemonEventsArgs([]string{"--explain", "--run", "run-1"}) })
	if strings.Count(jsonExplain, "\n") != 3 || !strings.Contains(jsonExplain, `"kind":"request"`) {
		t.Fatalf("piped explanation: %s", jsonExplain)
	}
	json := captureDaemonOutput(t, func() error {
		t.Setenv("SPARKWING_HOME", home)
		return runDaemonEventsArgs([]string{"--run", "run-1", "--kind", "queued", "-o", "json"})
	})
	page := decodeDaemonEventPage(t, json)
	if len(page.Records) != 1 || page.Records[0].Kind != "queued" || page.Truncated {
		t.Fatalf("events: %s", json)
	}
}

func TestDaemonEventsReportsEmptyJournalLocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SPARKWING_HOME", home)
	plain := captureDaemonOutput(t, func() error { return runDaemonEventsArgs([]string{"-o", "plain"}) })
	if !strings.Contains(plain, "No events are retained in "+filepath.Join(home, "wingd")) {
		t.Fatalf("empty journal: %q", plain)
	}
	t.Setenv("SPARKWING_HOME", home)
	json := captureDaemonOutput(t, func() error { return runDaemonEventsArgs([]string{"-o", "json"}) })
	page := decodeDaemonEventPage(t, json)
	if len(page.Records) != 0 || page.Truncated {
		t.Fatalf("empty JSON journal: %q", json)
	}
	t.Setenv("SPARKWING_HOME", home)
	if err := runDaemonEventsArgs([]string{"-o", "csv"}); err == nil || !strings.Contains(err.Error(), "pretty, json, plain") {
		t.Fatalf("invalid output mode: %v", err)
	}
}

func TestDaemonExplainIncludesOwnedSlots(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "wingd")
	for _, record := range []journal.Record{
		{Kind: "request", RunID: "node-slot", Data: map[string]any{"resources": map[string]any{"cores": 0.2}, "class": "batch", "priority": 0}},
		{Kind: "grant", RunID: "node-slot", Data: map[string]any{"owner_run_id": "run-1", "wait_ms": 12400, "backfill": true}},
		{Kind: "request", RunID: "refused-slot", DisplayRunID: "run-1", Data: map[string]any{"resources": map[string]any{"cores": 0.5}, "class": "batch", "priority": 0}},
		{Kind: "denied", RunID: "refused-slot", DisplayRunID: "run-1", Data: map[string]any{"reason": "cancelled", "decision": "fail", "nonblocking": false}},
		{Kind: "release", RunID: "node-slot", Data: map[string]any{"lease_id": "lease-1"}},
		{Kind: "grant", RunID: "other-slot", Data: map[string]any{"owner_run_id": "other-run"}},
	} {
		if err := appendDaemonRecord(dir, record); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SPARKWING_HOME", home)
	plain := captureDaemonOutput(t, func() error { return runDaemonEventsArgs([]string{"--explain", "--run", "run-1", "-o", "plain"}) })
	for _, fragment := range []string{"node-slot: Requested 0.2 cores", "node-slot: Admitted after 12.4s (backfill)", "run-1: Admission denied: cancelled", "node-slot: Released lease-1"} {
		if !strings.Contains(plain, fragment) {
			t.Errorf("missing %q in %s", fragment, plain)
		}
	}
	if strings.Contains(plain, "other-slot") {
		t.Fatalf("unrelated slot included: %s", plain)
	}
}

func TestDaemonExplainFollowsDescendantsTransitively(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "wingd")
	for _, record := range []journal.Record{
		{Kind: "request", RunID: "grandchild", Data: map[string]any{"resources": map[string]any{"cores": 1}, "class": "batch", "priority": 0}},
		{Kind: "grant", RunID: "grandchild", Data: map[string]any{"owner_run_id": "child", "wait_ms": 4}},
		{Kind: "grant", RunID: "child", Data: map[string]any{"owner_run_id": "root", "wait_ms": 2}},
		{Kind: "grant", RunID: "unrelated", Data: map[string]any{"wait_ms": 5}},
	} {
		if err := appendDaemonRecord(dir, record); err != nil {
			t.Fatal(err)
		}
	}
	output := captureDaemonOutput(t, func() error {
		t.Setenv("SPARKWING_HOME", home)
		return runDaemonEventsArgs([]string{"--explain", "--run", "root", "-o", "json"})
	})
	if strings.Count(output, `"run_id":"grandchild"`) != 2 || !strings.Contains(output, `"run_id":"child"`) || strings.Contains(output, `"run_id":"unrelated"`) {
		t.Fatalf("transitive timeline: %s", output)
	}
}

func TestDaemonJournalReportsSkippedRecords(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "wingd")
	if err := appendDaemonRecord(dir, journal.Record{Kind: "grant", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("bad json\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPARKWING_HOME", home)
	for _, run := range []func() error{
		func() error { return runDaemonEventsArgs([]string{"-o", "json"}) },
		func() error { return runDaemonEventsArgs([]string{"--explain", "--run", "run-1", "-o", "json"}) },
	} {
		warning := captureDaemonErrorOutput(t, func() error {
			_ = captureDaemonOutput(t, run)
			return nil
		})
		if !strings.Contains(warning, "Skipped 1 unreadable journal records") {
			t.Fatalf("skip warning: %q", warning)
		}
	}
}

var daemonRecords = []struct {
	name, kind string
	data       map[string]any
	want       string
}{
	{"start", "start", map[string]any{"version": "v1", "build_identity": "b1", "restored_leases": 0, "restored_waiters": 0}, "Daemon started (version v1)"},
	{"ready", "ready", map[string]any{"socket": "/tmp/d.sock"}, "Daemon ready at /tmp/d.sock"},
	{"shutdown", "shutdown", map[string]any{"reason": "drain"}, "Daemon stopped: drain"},
	{"drain begin", "drain_begin", nil, "Daemon began draining"},
	{"drain end", "drain_end", nil, "Daemon finished draining"},
	{"request", "request", map[string]any{"resources": map[string]any{"cores": 0.2, "memory_bytes": 1 << 30}, "class": "batch", "priority": 0}, "Requested 0.2 cores and 1.0 GiB (batch, priority 0)"},
	{"queued behind a run", "queued", map[string]any{"position": 1, "resource": "cores", "blocking_reason": "needs 2 cores", "blocker": "run-0", "wait_ms": 0}, "Queued behind run run-0: needs 2 cores"},
	{"queued again", "queued", map[string]any{"position": 2, "blocking_reason": "needs 2 cores", "wait_ms": 20000}, "Queued at position 2: needs 2 cores"},
	{"grant", "grant", map[string]any{"wait_ms": 12400, "backfill": true, "lease_id": "lease-1", "owner_run_id": "run-1"}, "Admitted after 12.4s (backfill)"},
	{"denied", "denied", map[string]any{"reason": "cancelled", "decision": "fail", "nonblocking": false}, "Admission denied: cancelled"},
	{"rejection", "rejection", map[string]any{"key": "cost_source", "reason": "unknown admission cost source"}, "Invalid request rejected: unknown admission cost source"},
	{"cancellation", "cancellation", map[string]any{"reason": "queued admission cancelled"}, "Admission cancelled: queued admission cancelled"},
	{"backfill", "backfill", map[string]any{"bypassed_by": "run-2", "backfill_count": 1}, "Backfilled past an older request"},
	{"contended", "contended", nil, "Ran under contention"},
	{"release", "release", map[string]any{"lease_id": "lease-1"}, "Released lease-1"},
	{"headroom sample", "headroom_sample", map[string]any{"target_cores": 2}, "Available capacity sampled: 2 cores"},
	{"handshake refused", "handshake_refused", map[string]any{"peer_version": "v0.60.0", "reason": "upgrade the pipeline pin"}, "Connection handshake refused: upgrade the pipeline pin"},
	{"handshake refused by v0.69", "handshake_refused", map[string]any{"message_type": "bad", "health_probe": false}, "Connection handshake refused: unsupported message bad"},
	{"dropped", "dropped", map[string]any{"count": 4}, "Journal dropped 4 records"},
}

func TestExplainEventRendersDaemonRecords(t *testing.T) {
	for _, tc := range daemonRecords {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(journal.Record{Kind: tc.kind, Data: tc.data})
			if err != nil {
				t.Fatal(err)
			}
			var record journal.Record
			if err := json.Unmarshal(body, &record); err != nil {
				t.Fatal(err)
			}
			if got := explainEvent(record); got != tc.want {
				t.Fatalf("explanation = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExplainEventPrintsUnknownKindWithoutRawJSON(t *testing.T) {
	unknown := explainEvent(journal.Record{Kind: "future_kind", Data: map[string]any{"sample": map[string]any{"cores": 2}, "count": 3}})
	if unknown != "future_kind: count=3 sample=(cores=2)" {
		t.Fatalf("unknown kind = %q", unknown)
	}
}

func TestDaemonEventsBoundsFilteredOutput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SPARKWING_HOME", home)
	dir := filepath.Join(home, "wingd")
	for i := range 55 {
		if err := appendDaemonRecord(dir, journal.Record{Kind: "queued", RunID: "run-1", Data: map[string]any{"position": i}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 10 {
		if err := appendDaemonRecord(dir, journal.Record{Kind: "queued", RunID: "other-run", Data: map[string]any{"position": i}}); err != nil {
			t.Fatal(err)
		}
	}
	first := decodeDaemonEventPage(t, captureDaemonOutput(t, func() error { return runDaemonEventsArgs([]string{"--run", "run-1"}) }))
	if len(first.Records) != 50 || first.Records[0].Data["position"] != float64(5) || first.Records[49].Data["position"] != float64(54) || !first.Truncated {
		t.Fatalf("first page: %+v", first)
	}
	all := decodeDaemonEventPage(t, captureDaemonOutput(t, func() error { return runDaemonEventsArgs([]string{"--run", "run-1", "--limit", "55"}) }))
	if len(all.Records) != 55 || all.Truncated {
		t.Fatalf("all records: %+v", all)
	}
}

func appendDaemonRecord(dir string, record journal.Record) error {
	if record.TS.IsZero() {
		record.TS = time.Now().UTC()
	}
	record.Source = "daemon"
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(append(body, '\n'))
	return errors.Join(writeErr, file.Close())
}
