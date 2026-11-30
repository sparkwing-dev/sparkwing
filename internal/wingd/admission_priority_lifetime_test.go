package wingd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestRunPrioritySurvivesGapBetweenJobs(t *testing.T) {
	t.Run("live", func(t *testing.T) { testRunPrioritySurvivesGap(t, false) })
	t.Run("restart", func(t *testing.T) { testRunPrioritySurvivesGap(t, true) })
}

func testRunPrioritySurvivesGap(t *testing.T, restart bool) {
	t.Helper()
	persistence := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, persistence)
	d.cfg.Runs = &priorityRunStates{live: []string{"land"}}
	submit := func(run, node string, priority int) AdmissionHTTPState {
		t.Helper()
		holder := wingwire.NodeHostParticipant(run, node)
		input := admissionTestInput(t, string(holder), 2)
		input.Request.Priority = priority
		return admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	}

	first := submit("land", "preconditions", 0)
	if first.Grant == nil {
		t.Fatal("preconditions did not receive a lease")
	}
	if restart {
		d = newHTTPAdmissionTest(t, persistence)
		d.cfg.Runs = &priorityRunStates{live: []string{"land"}}
	}
	response := admissionHTTPCall(t, d, http.MethodPost, "/priority", wingwire.SetPriority{RunID: "land", Priority: 10})
	var ack wingwire.SetPriorityAck
	if err := json.Unmarshal(response.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !ack.Found || !ack.Holding {
		t.Fatalf("set priority returned HTTP %d: %+v", response.Code, ack)
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+first.ID, nil))

	if restart {
		d = newHTTPAdmissionTest(t, persistence)
		d.cfg.Runs = &priorityRunStates{live: []string{"land"}}
	}
	if holder := submit("build", "compile", 0); holder.Grant == nil {
		t.Fatal("competing build did not receive a lease")
	}
	if competitor := submit("push", "check", 5); competitor.Queued == nil {
		t.Fatal("push check did not enter the queue")
	}
	fast := submit("land", "fast", 0)
	if fast.Queued == nil || fast.Queued.Position != 1 {
		t.Fatalf("later land job lost the run priority after preconditions released the last lease: %+v", fast.Queued)
	}
}

type priorityRunStates struct {
	FuncRunStore
	live      []string
	lookupErr error
}

func (s *priorityRunStates) LiveRunIDs(_ context.Context, ids []string) (map[string]bool, error) {
	live := make(map[string]bool)
	for _, id := range ids {
		live[id] = slices.Contains(s.live, id)
	}
	return live, s.lookupErr
}

func TestRunPriorityLookupFailureDoesNotChangeRank(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.cfg.Runs = &priorityRunStates{lookupErr: errors.New("store temporarily unavailable")}
	id := string(wingwire.NodeHostParticipant("land", "build"))
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, id, 2)))
	reply := admissionHTTPCall(t, d, http.MethodPost, "/priority", wingwire.SetPriority{RunID: "land", Priority: 10})
	if reply.Code != http.StatusServiceUnavailable {
		t.Fatalf("priority lookup failure returned HTTP %d: %s", reply.Code, reply.Body.String())
	}
	if priority := d.ledger.EffectivePriority(id, "", 0); priority != 0 {
		t.Fatalf("lookup failure changed priority to %d", priority)
	}
}

func TestRunPriorityRetainsRankWhenOnlyChildHolds(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.cfg.Runs = &priorityRunStates{live: []string{"parent", "child"}}
	parent := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "parent", 1)))
	if parent.Grant == nil {
		t.Fatal("parent did not receive a lease")
	}
	input := admissionTestInput(t, string(wingwire.NodeHostParticipant("child", "build")), 1)
	input.Request.OwnerRunID = "parent"
	input.Request.OwnerLeaseToken = parent.Grant.LeaseToken
	child := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	if child.Grant == nil {
		t.Fatal("child did not receive a lease")
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+parent.ID, nil))
	reply := admissionHTTPCall(t, d, http.MethodPost, "/priority", wingwire.SetPriority{RunID: "parent", Priority: 10})
	var ack wingwire.SetPriorityAck
	if err := json.Unmarshal(reply.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	if reply.Code != http.StatusOK || !ack.Found || ack.Participants != 1 {
		t.Fatalf("priority request did not match the one child: HTTP %d: %+v", reply.Code, ack)
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+child.ID, nil))
	if got := d.ledger.EffectivePriority("parent", "", 0); got != 10 {
		t.Fatalf("parent lost the retained priority after its last child: %d", got)
	}
}

func TestRunPrioritySweepPersistsRemovalOfTerminalRuns(t *testing.T) {
	persistence := &admissionMemoryStore{}
	daemon := newHTTPAdmissionTest(t, persistence)
	daemon.cfg.Runs = &priorityRunStates{live: []string{"live"}}
	daemon.ledger.RetainRunPriority("live", 10)
	daemon.ledger.RetainRunPriority("finished", 20)
	if err := daemon.commitAdmissionLocked(); err != nil {
		t.Fatal(err)
	}
	persistence.fail = true
	if err := daemon.sweepLocalRunPriorities(t.Context()); err == nil {
		t.Fatal("failed store save did not fail sweep")
	}
	priority := daemon.ledger.Snapshot().PriorityOverrides
	if priority["live"] != 10 || priority["finished"] != 20 {
		t.Fatalf("failed save changed overrides: %v", priority)
	}
	persistence.fail = false
	if err := daemon.sweepLocalRunPriorities(t.Context()); err != nil {
		t.Fatal(err)
	}
	restored := newHTTPAdmissionTest(t, persistence)
	priority = restored.ledger.Snapshot().PriorityOverrides
	if priority["live"] != 10 {
		t.Fatalf("live run priority was lost after sweep: %v", priority)
	}
	if _, ok := priority["finished"]; ok {
		t.Fatalf("finished run retained priority after sweep: %v", priority)
	}
}
