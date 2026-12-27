package localcontroller

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestMachineAdmissionWaitAndGrantPersistInRunEvents(t *testing.T) {
	var binding Binding
	c := openFixture(t, func(_ context.Context, b Binding) (Services, error) { binding = b; return serviceFixture(b), nil })
	seedOwner(t, binding, "run", false)
	holder := wingwire.NodeHostParticipant("run", "compile/assets")
	for _, kind := range []string{"queued", "grant"} {
		if err := c.RecordAdmissionEvent(t.Context(), string(holder), kind, time.Unix(1, 0), map[string]any{"position": 2, "blocking_reason": "needs 2 cores, 1 available", "wait_ms": 1200, "blocker": "private-other-run", "lease_id": "private-lease"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.RecordAdmissionEvent(t.Context(), string(wingwire.NodeHostParticipant(string(wingwire.RemoteRunID("https://remote", "run")), "job")), "queued", time.Unix(1, 0), nil); err != nil {
		t.Fatal(err)
	}
	events, err := binding.Tenant.ListEventsAfter(t.Context(), "run", 0, 100)
	if err != nil || len(events) != 2 {
		t.Fatalf("run events: %+v %v", events, err)
	}
	for i, event := range events {
		want := []string{runstate.EventAdmissionQueued, runstate.EventAdmissionGranted}[i]
		var data struct {
			Reason string `json:"blocking_reason"`
			Wait   int    `json:"wait_ms"`
		}
		if event.Kind != want || event.NodeID != "compile/assets" || json.Unmarshal(event.Payload, &data) != nil || data.Reason != "needs 2 cores, 1 available" || data.Wait != 1200 || strings.Contains(string(event.Payload), "private") {
			t.Fatalf("admission event: %+v %s", event, event.Payload)
		}
	}
}

func TestMachineGrantStartsAttemptWhenItsEventIsRefused(t *testing.T) {
	var binding Binding
	c := openFixture(t, func(_ context.Context, b Binding) (Services, error) { binding = b; return serviceFixture(b), nil })
	seedOwner(t, binding, "run", false)
	db := stateSQL(t, binding)
	probed, granted := time.Unix(100, 0), time.Unix(838, 0)
	for _, seed := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,claimed_by,capability_prefix,generation,attempt,started_at,lease_expires_at) VALUES (?,'run','job','running',?,?,'owner','claim',1,1,?,?)`, []any{binding.Tenant.Team(), []byte(`{"id":"job"}`), []byte(`{}`), probed.UnixNano(), granted.Add(time.Hour).UnixNano()}},
		{`INSERT INTO node_attempts(team,run_id,node_id,attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at) VALUES (?,'run','job',1,1,'owner','claim','local','local','local',?)`, []any{binding.Tenant.Team(), probed.UnixNano()}},
		{`INSERT INTO run_event_counters(team,run_id,event_count,event_bytes) VALUES (?,'run',?,0) ON CONFLICT(team,run_id) DO UPDATE SET event_count=excluded.event_count`, []any{binding.Tenant.Team(), int64(math.MaxInt64)}},
	} {
		if _, err := db.ExecContext(t.Context(), seed.query, seed.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.RecordAdmissionEvent(t.Context(), string(wingwire.NodeHostParticipant("run", "job")), "grant", granted, nil); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("event past the run's count returned %v, want its refusal", err)
	}
	row, err := binding.Tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "job"})
	if err != nil || row.StartedAt == nil || !row.StartedAt.Equal(granted) {
		t.Fatalf("attempt started at %v, want its grant at %v: %v", row.StartedAt, granted, err)
	}
}
