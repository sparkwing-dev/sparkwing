package wingd

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type admissionEventRecorder struct {
	RunStore
	kinds []string
	data  []map[string]any
}

func (s *admissionEventRecorder) RecordAdmissionEvent(holder, kind string, data map[string]any) error {
	s.kinds = append(s.kinds, kind)
	s.data = append(s.data, data)
	return nil
}

func TestAdmissionDecisionsReachRunEventsWithoutJournal(t *testing.T) {
	recorder := &admissionEventRecorder{}
	d := &Daemon{cfg: Config{Runs: recorder, Now: func() time.Time { return time.Unix(30, 0) }}}
	c := &conn{runID: "run/node-host/am9i", startAt: time.Unix(10, 0)}
	d.recordJournal("queued", c, map[string]any{"blocking_reason": "needs 2 cores, 1 available", "position": 2})
	d.recordJournal("grant", c, map[string]any{"wait_ms": int64(20000)})
	if len(recorder.kinds) != 2 || recorder.kinds[0] != "queued" || recorder.kinds[1] != "grant" || recorder.data[0]["wait_ms"] != int64(20000) || recorder.data[0]["blocking_reason"] != "needs 2 cores, 1 available" || recorder.data[1]["wait_ms"] != int64(20000) {
		t.Fatalf("admission events lost: %+v %+v", recorder.kinds, recorder.data)
	}
}

func TestAdmissionRefreshKeepsLiveQueueStateWithoutWritingEveryUpdate(t *testing.T) {
	now := time.Unix(30, 0)
	recorder := &admissionEventRecorder{}
	participant := &conn{ticketID: "ticket", runID: "run/node-host/am9i", startAt: now}
	ticket := &admissionTicket{Result: AdmissionHTTPState{State: "queued"}}
	ledger, err := admission.New(admission.Config{})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{
		cfg:              Config{Runs: recorder, Now: func() time.Time { return now }},
		admissionTickets: map[string]*admissionTicket{"ticket": ticket},
		ledger:           ledger,
	}
	initial := &wingwire.Queued{Position: 20, QueueLength: 50, BlockingReason: "needs 2 cores, 1 available"}
	d.recordJournal("queued", participant, map[string]any{"position": initial.Position})
	d.captureAdmissionDeliveriesLocked([]delivery{{participant, initial}})

	for i := 1; i <= 18; i++ {
		now = now.Add(500 * time.Millisecond)
		update := &wingwire.Queued{Position: 20 - i, QueueLength: 50, BlockingReason: initial.BlockingReason}
		d.captureAdmissionDeliveriesLocked([]delivery{{participant, update}})
		if got := ticket.Result.Queued; got == nil || *got != *update {
			t.Fatalf("live queue state = %+v, want %+v", got, update)
		}
	}
	if got := len(recorder.kinds); got != 1 {
		t.Errorf("persisted %d queue events during a nine-second refresh burst, want one", got)
	}

	latest := ticket.Result.Queued
	now = now.Add(time.Second)
	d.captureAdmissionDeliveriesLocked([]delivery{{participant, latest}})
	if got := len(recorder.kinds); got != 2 || recorder.data[got-1]["position"] != latest.Position {
		t.Errorf("persisted queue events = %+v, want the initial position and the latest refresh", recorder.data)
	}

	now = now.Add(10 * time.Second)
	d.captureAdmissionDeliveriesLocked([]delivery{{participant, latest}})
	if got := len(recorder.kinds); got != 2 {
		t.Errorf("persisted %d queue events after an unchanged interval, want two", got)
	}

	restored := &admissionTicket{Result: ticket.Result}
	d.admissionTickets[participant.ticketID] = restored
	d.captureAdmissionDeliveriesLocked([]delivery{{participant, latest}})
	if got := len(recorder.kinds); got != 3 {
		t.Errorf("persisted %d queue events after restoring the ticket, want three", got)
	}
}
