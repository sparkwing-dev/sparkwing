package wingd_test

import (
	"context"
	"maps"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/journal"
)

func TestJournalRecordsQueueBlockerAndGrant(t *testing.T) {
	home := shortHome(t)
	td := startDaemon(t, wingd.Config{Home: home, Sampler: newFakeSampler(8, 8<<30)})
	holderClient := ensure(t, home, "")
	defer holderClient.Close()
	queuedClient := ensure(t, home, "")
	defer queuedClient.Close()
	holder := mustAcquire(t, holderClient, coreReq("holder", 5))
	deniedClient := ensure(t, home, "")
	deniedReq := coreReq("nonblocking", 5)
	deniedReq.NonBlocking = true
	if lease, err := deniedClient.Acquire(context.Background(), deniedReq, nil); err == nil {
		_ = lease.Release()
		t.Fatal("nonblocking request acquired cores another run holds")
	}
	state, err := client.Query(t.Context(), client.Options{Home: home})
	if err != nil || len(state.Waiters) != 0 {
		t.Fatalf("nonblocking refusal left a waiter: %+v, %v", state.Waiters, err)
	}
	positions, result := acquireAsync(t, queuedClient, coreReq("waiting", 5))
	waitForQueue(t, positions)
	if err := holder.Release(); err != nil {
		t.Fatal(err)
	}
	granted := waitResult(t, result, 10*time.Second)
	if granted.err != nil {
		t.Fatal(granted.err)
	}
	if err := granted.lease.Release(); err != nil {
		t.Fatal(err)
	}
	td.stopAndWait(t)
	dir, err := wingd.StateDir(home)
	if err != nil {
		t.Fatal(err)
	}
	records, _, err := journal.ReadWithStats(dir)
	if err != nil {
		t.Fatal(err)
	}
	var requested, queued, grantedRecord, denied bool
	for _, record := range records {
		if record.RunID == "nonblocking" && (record.Kind == "queued" || record.Kind == "grant") {
			t.Fatalf("nonblocking refusal recorded admission: %+v", record)
		}
		if record.RunID == "nonblocking" && record.Kind == "denied" {
			denied = record.Data["reason"] == "capacity" && record.Data["nonblocking"] == true
		}
		if record.RunID != "waiting" {
			continue
		}
		switch record.Kind {
		case "request":
			requested = record.Data["resources"] != nil
		case "queued":
			queued = record.Data["resource"] == "cores" && record.Data["blocker"] == "holder"
		case "grant":
			_, grantedRecord = record.Data["wait_ms"]
		}
	}
	if !requested || !queued || !grantedRecord || !denied {
		t.Fatalf("missing admission evidence: request=%t queued=%t grant=%t denied=%t records=%+v", requested, queued, grantedRecord, denied, records)
	}
}

func TestHealthProbeProducesNoConnectionJournalRecords(t *testing.T) {
	home := shortHome(t)
	td := startDaemon(t, wingd.Config{Home: home, Sampler: newFakeSampler(8, 16<<30)})
	if err := probeHome(context.Background(), home); err != nil {
		t.Fatal(err)
	}
	socket, err := wingd.EnsureSocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	incomplete, err := wingd.DialSocket(context.Background(), socket, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = incomplete.Close()
	td.stopAndWait(t)
	dir, err := wingd.StateDir(home)
	if err != nil {
		t.Fatal(err)
	}
	records, _, err := journal.ReadWithStats(dir)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, record := range records {
		kinds[record.Kind] = true
	}
	if want := map[string]bool{"start": true, "headroom_sample": true, "ready": true, "shutdown": true}; !maps.Equal(kinds, want) {
		t.Fatalf("a probed controller recorded %v, want only its own lifecycle %v", kinds, want)
	}
}

func TestJournalOwnedNodeAdmissionPreservesIdentity(t *testing.T) {
	home := shortHome(t)
	td := startDaemon(t, wingd.Config{Home: home, Sampler: newFakeSampler(8, 8<<30)})
	parentClient := ensure(t, home, "")
	parent := mustAcquire(t, parentClient, coreReq("parent-run", 1))
	nodeClient := ensure(t, home, "")
	req := coreReq("node-slot", 0.2)
	req.OwnerRunID = "parent-run"
	req.OwnerLeaseToken = parent.Token
	req.Pipeline = "test-pipeline"
	req.SubLease = true
	node := mustAcquire(t, nodeClient, req)
	if err := node.Release(); err != nil {
		t.Fatal(err)
	}
	if err := parent.Release(); err != nil {
		t.Fatal(err)
	}
	td.stopAndWait(t)
	dir, err := wingd.StateDir(home)
	if err != nil {
		t.Fatal(err)
	}
	records, _, err := journal.ReadWithStats(dir)
	if err != nil {
		t.Fatal(err)
	}
	grant := false
	for _, record := range records {
		if record.Data != nil {
			checkJournalDataKeys(t, record.Data)
		}
		if record.Kind == "grant" && record.RunID == "node-slot" {
			grant = record.Data["owner_run_id"] == "parent-run" && record.Pipeline == "test-pipeline" && record.PID == os.Getpid()
		}
	}
	if !grant {
		t.Fatalf("missing owned node admission identity: %+v", records)
	}
}

var snakeCase = regexp.MustCompile(`^[a-z0-9_]+$`)

func checkJournalDataKeys(t *testing.T, value any) {
	t.Helper()
	switch v := value.(type) {
	case nil:
		t.Fatal("journal data contains null")
	case map[string]any:
		for key, child := range v {
			if !snakeCase.MatchString(key) {
				t.Errorf("journal key %q is not snake_case", key)
			}
			checkJournalDataKeys(t, child)
		}
	case []any:
		for _, child := range v {
			checkJournalDataKeys(t, child)
		}
	}
}
