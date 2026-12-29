package wingd

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type terminalAdmissionRuns struct {
	FuncRunStore
	terminal  []string
	cancelled []string
}

type slowStartupAdmissionRuns struct {
	terminalAdmissionRuns
	firstLookup bool
}

func (s *slowStartupAdmissionRuns) TerminalRunIDs(ctx context.Context, ids []string) (map[string]bool, error) {
	if s.firstLookup {
		s.firstLookup = false
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.terminalAdmissionRuns.TerminalRunIDs(ctx, ids)
}

func (s terminalAdmissionRuns) TerminalRunIDs(_ context.Context, ids []string) (map[string]bool, error) {
	terminal := make(map[string]bool)
	for _, id := range ids {
		if slices.Contains(s.cancelled, id) {
			terminal[id] = true
		} else if slices.Contains(s.terminal, id) {
			terminal[id] = false
		}
	}
	return terminal, nil
}

func TestAdmissionReclaimsTerminalRunWithLiveRunner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		d.cfg.Runs = &terminalAdmissionRuns{terminal: []string{"finished"}}
		submit := func(run string) AdmissionHTTPState {
			t.Helper()
			input := admissionTestInput(t, string(wingwire.NodeHostParticipant(run, "build")), 2)
			return admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
		}
		live := submit("live")
		stale := submit("finished")
		unknown := submit("standalone")
		if live.Grant == nil || stale.Queued == nil || unknown.Queued == nil {
			t.Fatalf("expected a grant and two waiters: %s, %s, %s", live.State, stale.State, unknown.State)
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go d.admissionLivenessLoop(ctx)
		get := func(id string) AdmissionHTTPState {
			t.Helper()
			return admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, "/requests/"+id, nil))
		}
		for range 3 {
			time.Sleep(admissionPollDuration)
			get(live.ID)
			get(unknown.ID)
		}
		time.Sleep(time.Second)
		synctest.Wait()

		if got := get(stale.ID); got.Cancel == nil {
			t.Errorf("terminal run still owns an admission ticket: %+v", got)
		}
		if got := get(live.ID); got.Grant == nil {
			t.Errorf("live run lost its grant: %+v", got)
		}
		if got := get(unknown.ID); got.Queued == nil || got.Queued.Position != 1 {
			t.Errorf("standalone work did not advance: %+v", got)
		}
	})
}

func TestTerminalAdmissionKeepsMeasuredGrantCharged(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.cfg.Runs = &terminalAdmissionRuns{terminal: []string{"finished"}}
	input := admissionTestInput(t, string(wingwire.NodeHostParticipant("finished", "build")), 2)
	held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	if held.Grant == nil {
		t.Fatalf("expected measured grant, got %s", held.State)
	}
	process := map[string]any{"pid": input.RootPID, "process_birth": input.ProcessBirth}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests/"+held.ID+"/process", process))

	if err := d.sweepTerminalAdmission(t.Context()); err != nil {
		t.Fatal(err)
	}
	ticket := d.admissionTickets[held.ID]
	if ticket.Result.Cancel == nil || !ticket.Active {
		t.Fatalf("measured grant must remain charged after cancellation: %+v", ticket.Result)
	}
	next := admissionTestInput(t, "next", 2)
	if got := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", next)); got.Queued == nil {
		t.Fatalf("measured grant stopped counting against capacity: %s", got.State)
	}
}

func TestTerminalAdmissionRetriesFailedCommit(t *testing.T) {
	persistence := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, persistence)
	d.cfg.Runs = &terminalAdmissionRuns{terminal: []string{"finished"}}
	input := admissionTestInput(t, string(wingwire.NodeHostParticipant("finished", "build")), 2)
	held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	if held.Grant == nil {
		t.Fatalf("expected grant, got %s", held.State)
	}
	persistence.fail = true
	if err := d.sweepTerminalAdmission(t.Context()); err == nil {
		t.Fatal("sweep accepted a failed commit")
	}
	if ticket := d.admissionTickets[held.ID]; !ticket.Active || ticket.Result.Grant == nil {
		t.Fatalf("failed sweep did not restore the grant: %+v", ticket.Result)
	}
	persistence.fail = false
	if err := d.sweepTerminalAdmission(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ticket := d.admissionTickets[held.ID]; ticket.Active || ticket.Result.Cancel == nil {
		t.Fatalf("retry did not release the grant: %+v", ticket.Result)
	}
}

func TestTerminalAdmissionStartupPreservesStandaloneTicket(t *testing.T) {
	persistence := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, persistence)
	input := admissionTestInput(t, "standalone", 2)
	held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	if held.Grant == nil {
		t.Fatalf("expected standalone grant, got %s", held.State)
	}
	restarted, err := New(Config{
		Home: t.TempDir(), Sampler: admissionTestSampler{}, AdmissionStore: persistence,
		HeadroomFraction: -1, Runs: &terminalAdmissionRuns{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.initLedger(); err != nil {
		t.Fatal(err)
	}
	if got := restarted.admissionTickets[held.ID]; got == nil || !got.Active || got.Result.Grant == nil {
		t.Fatal("startup discarded a standalone grant")
	}
}

func TestTerminalAdmissionStartupDefersSlowLookupToSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		persistence := &admissionMemoryStore{}
		d := newHTTPAdmissionTest(t, persistence)
		input := admissionTestInput(t, string(wingwire.NodeHostParticipant("finished", "build")), 2)
		held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
		if held.Grant == nil {
			t.Fatalf("expected grant, got %s", held.State)
		}
		runs := &slowStartupAdmissionRuns{
			terminalAdmissionRuns: terminalAdmissionRuns{terminal: []string{"finished"}},
			firstLookup:           true,
		}
		var log strings.Builder
		restarted, err := New(Config{
			Home: t.TempDir(), Sampler: admissionTestSampler{}, AdmissionStore: persistence,
			HeadroomFraction: -1, Runs: runs,
			Logf: func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) },
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := restarted.initLedger(); err != nil {
			t.Fatalf("startup failed after a terminal admission lookup timed out: %v", err)
		}
		if !strings.Contains(log.String(), "context deadline exceeded") {
			t.Fatalf("startup did not log the lookup failure: %s", log.String())
		}
		if got := restarted.admissionTickets[held.ID]; got == nil || !got.Active {
			t.Fatal("startup discarded the grant before verifying its run was terminal")
		}
		if err := restarted.sweepTerminalAdmission(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := restarted.admissionTickets[held.ID]; got == nil || got.Active || got.Result.Cancel == nil {
			t.Fatal("the sweep did not release the grant")
		}
	})
}

func TestTerminalAdmissionRecoversOwnerLinkedWork(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		startup, cancelled, releaseOwner bool
	}{
		{name: "finished/periodic"},
		{name: "finished/startup", startup: true},
		{name: "cancelled/periodic", cancelled: true},
		{name: "cancelled/startup", startup: true, cancelled: true},
		{name: "cancelled_after_owner_released/periodic", cancelled: true, releaseOwner: true},
		{name: "cancelled_after_owner_released/startup", startup: true, cancelled: true, releaseOwner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			persistence := &admissionMemoryStore{}
			d := newHTTPAdmissionTest(t, persistence)
			owner := admissionTestInput(t, "finished", 2)
			held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", owner))
			if held.Grant == nil {
				t.Fatal("owner did not receive a grant")
			}
			child := admissionTestInput(t, string(wingwire.NodeHostParticipant("live", "build")), 2)
			child.Request.OwnerRunID = "finished"
			child.Request.OwnerLeaseToken = held.Grant.LeaseToken
			queued := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", child))
			if ticket := d.admissionTickets[queued.ID]; queued.Queued == nil || ticket.participant.ownerRunID != "finished" {
				t.Fatal("live job did not queue with its validated owner link")
			}
			if tc.releaseOwner {
				admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+held.ID, nil))
				if got := d.admissionTickets[queued.ID]; got.Result.Grant == nil {
					t.Fatal("owner-linked job did not receive its own grant")
				}
			}
			runs := &terminalAdmissionRuns{terminal: []string{"finished"}}
			if tc.cancelled {
				runs.cancelled = []string{"finished"}
			}
			if tc.startup {
				var err error
				d, err = New(Config{
					Home: t.TempDir(), Sampler: admissionTestSampler{}, AdmissionStore: persistence,
					HeadroomFraction: -1, Runs: runs,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := d.initLedger(); err != nil {
					t.Fatal(err)
				}
			} else {
				d.cfg.Runs = runs
				if err := d.sweepTerminalAdmission(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			got := d.admissionTickets[queued.ID]
			if tc.cancelled {
				if got != nil && (got.Active || got.Result.Cancel == nil) {
					t.Fatal("cancelled owner left its linked job active")
				}
			} else if got == nil || !got.Active || got.Result.Grant == nil {
				t.Fatal("terminal cleanup did not preserve and admit the live linked job")
			}
			revision := d.admissionRevision
			if err := d.sweepTerminalAdmission(t.Context()); err != nil {
				t.Fatal(err)
			}
			if d.admissionRevision != revision {
				t.Fatal("repeat sweep committed a machine revision without changing a ticket")
			}
		})
	}
}
