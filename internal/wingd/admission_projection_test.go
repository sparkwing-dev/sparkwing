package wingd

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type blockedAdmissionProjection struct {
	RunStore
	entered chan string
	release chan struct{}
}

func (*blockedAdmissionProjection) IsRunTerminal(wingwire.RunID) (bool, error) { return false, nil }

func (s *blockedAdmissionProjection) RecordAdmissionEvent(ctx context.Context, _, kind string, _ time.Time, _ map[string]any) error {
	s.entered <- kind
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestMachineAdmissionCommitDoesNotWaitForRunEventProjection(t *testing.T) {
	persistence := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, persistence)
	recorder := &blockedAdmissionProjection{entered: make(chan string, 1), release: make(chan struct{})}
	d.cfg.Runs = recorder
	stopProjection := d.startAdmissionProjection(t.Context())
	client, server := net.Pipe()

	request := admissionHTTPRequest(t, t.Context(), http.MethodPost, "/requests", admissionTestInput(t, "holder", 2))
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		d.admissionHTTP(http.NotFoundHandler()).ServeHTTP(response, request)
		_, _ = server.Write([]byte{1})
	}()
	defer func() {
		close(recorder.release)
		_ = client.Close()
		<-done
		stopProjection()
		select {
		case kind := <-recorder.entered:
			if kind != "grant" {
				t.Errorf("projected %q, want grant", kind)
			}
		default:
			t.Error("projector never received the grant")
		}
	}()
	if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(client, make([]byte, 1)); err != nil {
		t.Error("machine admission waited for the run event projection:", err)
		return
	}
	if state := admissionResponse(t, response); state.Grant == nil {
		t.Fatalf("machine admission returned no grant: %+v", state)
	}
}

func TestMachineAdmissionFailedCommitDoesNotProjectGrant(t *testing.T) {
	persistence := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, persistence)
	d.admissionProjection = make(chan admissionRunEvent, 2)
	input := admissionTestInput(t, "holder", 2)

	persistence.fail = true
	if reply := admissionHTTPCall(t, d, http.MethodPost, "/requests", input); reply.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed save returned HTTP %d", reply.Code)
	}
	if got := len(d.admissionProjection); got != 0 {
		t.Fatalf("failed save published %d events", got)
	}

	persistence.fail = false
	if got := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input)); got.Grant == nil {
		t.Fatalf("retried request received no grant: %+v", got)
	}
	if got := len(d.admissionProjection); got != 1 {
		t.Fatalf("retried request published %d events, want one", got)
	}
	if event := <-d.admissionProjection; event.kind != "grant" || event.holder != "holder" {
		t.Fatalf("unexpected projected event: %+v", event)
	}
}

func TestAdmissionProjectionShutdownCancelsBlockedObserver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recorder := &blockedAdmissionProjection{entered: make(chan string, 2), release: make(chan struct{})}
		var log strings.Builder
		d := &Daemon{cfg: Config{Runs: recorder, Logf: func(format string, args ...any) {
			fmt.Fprintf(&log, format+"\n", args...)
		}}}
		stopProjection := d.startAdmissionProjection(t.Context())
		d.stageAdmissionRunEvent("holder", "queued", nil)
		d.stageAdmissionRunEvent("holder", "grant", nil)
		d.publishAdmissionRunEvents()
		<-recorder.entered

		started := time.Now()
		stopProjection()
		if elapsed := time.Since(started); elapsed != apiDrainWindow {
			t.Errorf("projection shutdown took %s, want %s", elapsed, apiDrainWindow)
		}
		if !strings.Contains(log.String(), "shutdown deadline dropped 1 records") {
			t.Errorf("missing abandoned event report: %s", log.String())
		}
	})
}

type timedAdmissionProjection struct {
	RunStore
	release chan struct{}
	times   map[string]time.Time
}

func (s *timedAdmissionProjection) RecordAdmissionEvent(_ context.Context, _, kind string, at time.Time, _ map[string]any) error {
	<-s.release
	s.times[kind] = at
	return nil
}

func TestDelayedAdmissionProjectionKeepsTheGrantTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recorder := &timedAdmissionProjection{release: make(chan struct{}), times: map[string]time.Time{}}
		d := &Daemon{cfg: Config{Runs: recorder}}
		stopProjection := d.startAdmissionProjection(t.Context())
		d.stageAdmissionRunEvent("holder", "queued", nil)
		time.Sleep(time.Minute)
		granted := time.Now()
		d.stageAdmissionRunEvent("holder", "grant", nil)
		d.publishAdmissionRunEvents()
		synctest.Wait()
		time.Sleep(time.Minute)
		close(recorder.release)
		stopProjection()
		if got := recorder.times["grant"]; !got.Equal(granted) {
			t.Errorf("grant recorded at %v, want its own time %v", got, granted)
		}
	})
}

func TestAdmissionProjectionReportsWhyStagedEventsWereDropped(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop bool
		want string
	}{
		{name: "full", want: "buffer full, dropped 1 records"},
		{name: "stopped", stop: true, want: "projection stopped, dropped 1 records"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log strings.Builder
			d := &Daemon{cfg: Config{Logf: func(format string, args ...any) {
				fmt.Fprintf(&log, format+"\n", args...)
			}}}
			d.admissionProjection = make(chan admissionRunEvent, 1)
			d.admissionProjection <- admissionRunEvent{}
			d.stageAdmissionRunEvent("holder", "queued", nil)
			if tc.stop {
				d.admissionProjection = nil
			}
			d.publishAdmissionRunEvents()
			d.publishAdmissionRunEvents()
			if got := log.String(); got != "run admission events: "+tc.want+"\n" {
				t.Errorf("wrong drop report: %q", got)
			}
		})
	}
}
