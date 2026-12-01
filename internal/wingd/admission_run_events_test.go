package wingd

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestAdmissionDecisionsReachRunEventsWithoutJournal(t *testing.T) {
	d := &Daemon{cfg: Config{Now: func() time.Time { return time.Unix(30, 0) }}, admissionProjection: make(chan admissionRunEvent, 2)}
	c := &conn{runID: "run/node-host/am9i", startAt: time.Unix(10, 0)}
	d.recordJournal("queued", c, map[string]any{"blocking_reason": "needs 2 cores, 1 available", "position": 2})
	d.recordJournal("grant", c, map[string]any{"wait_ms": int64(20000)})
	d.publishAdmissionRunEvents()
	if got := len(d.admissionProjection); got != 2 {
		t.Fatalf("got %d events, want two", got)
	}
	queued, grant := <-d.admissionProjection, <-d.admissionProjection
	if queued.kind != "queued" || grant.kind != "grant" || queued.data["wait_ms"] != int64(20000) || queued.data["blocking_reason"] != "needs 2 cores, 1 available" || grant.data["wait_ms"] != int64(20000) {
		t.Fatalf("admission events lost: %+v %+v", queued, grant)
	}
}

func TestAdmissionRefreshKeepsLiveQueueStateWithoutWritingEveryUpdate(t *testing.T) {
	now := time.Unix(30, 0)
	participant := &conn{ticketID: "ticket", runID: "run/node-host/am9i", startAt: now}
	ticket := &admissionTicket{Result: AdmissionHTTPState{State: "queued"}}
	ledger, err := admission.New(admission.Config{})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{
		cfg:                 Config{Now: func() time.Time { return now }},
		admissionProjection: make(chan admissionRunEvent, 3),
		admissionTickets:    map[string]*admissionTicket{"ticket": ticket},
		ledger:              ledger,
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
	if got := len(d.admissionRunEvents); got != 1 {
		t.Errorf("persisted %d queue events during a nine-second refresh burst, want one", got)
	}

	latest := ticket.Result.Queued
	now = now.Add(time.Second)
	d.captureAdmissionDeliveriesLocked([]delivery{{participant, latest}})
	if got := len(d.admissionRunEvents); got != 2 || d.admissionRunEvents[got-1].data["position"] != latest.Position {
		t.Errorf("persisted queue events = %+v, want the initial position and the latest refresh", d.admissionRunEvents)
	}

	now = now.Add(10 * time.Second)
	d.captureAdmissionDeliveriesLocked([]delivery{{participant, latest}})
	if got := len(d.admissionRunEvents); got != 2 {
		t.Errorf("persisted %d queue events after an unchanged interval, want two", got)
	}

	restored := &admissionTicket{Result: ticket.Result}
	d.admissionTickets[participant.ticketID] = restored
	d.captureAdmissionDeliveriesLocked([]delivery{{participant, latest}})
	if got := len(d.admissionRunEvents); got != 3 {
		t.Errorf("persisted %d queue events after restoring the ticket, want three", got)
	}
}
