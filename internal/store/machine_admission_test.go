package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestMachineAdmissionStateRoundTrip(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	if state, err := st.LoadMachineAdmission(t.Context()); err != nil || state != nil {
		t.Fatalf("empty state = %s, %v", state, err)
	}
	first := []byte(`{"version":1,"ledger":{"arrival_seq":4},"requests":{"key":"ticket"}}`)
	if err := st.SaveMachineAdmission(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = target.Open(t)
	if state, err := st.LoadMachineAdmission(t.Context()); err != nil || !bytes.Equal(state, first) {
		t.Fatalf("reopened state = %s, %v; want %s", state, err, first)
	}
	second := []byte(`{"version":1,"ledger":{},"requests":{}}`)
	if err := st.SaveMachineAdmission(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	if state, err := st.LoadMachineAdmission(t.Context()); err != nil || !bytes.Equal(state, second) {
		t.Fatalf("replaced state = %s, %v; want %s", state, err, second)
	}
	var count int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM local_machine_admission`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("state rows = %d, %v; want one", count, err)
	}
}

func TestMachineAdmissionFailedSaveKeepsCommittedState(t *testing.T) {
	st := storetest.Open(t)
	want := []byte(`{"version":1,"requests":{"old":"queued"}}`)
	if err := st.SaveMachineAdmission(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMachineAdmission(t.Context(), []byte(`{"broken"`)); err == nil {
		t.Fatal("saved malformed JSON")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := st.SaveMachineAdmission(ctx, []byte(`{"version":1}`)); err == nil {
		t.Fatal("saved state after cancellation")
	}
	if state, err := st.LoadMachineAdmission(t.Context()); err != nil || !bytes.Equal(state, want) {
		t.Fatalf("state after failed saves = %s, %v; want %s", state, err, want)
	}
}

func TestMachineAdmissionRestartPreservesQueueOrderAndGrants(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	ledger, err := admission.New(admission.Config{TotalCores: 2})
	if err != nil {
		t.Fatal(err)
	}
	var holder admission.Lease
	for _, id := range []string{"holder", "first", "second"} {
		decision, _, err := ledger.Submit(admission.Request{ID: id, Cores: 2})
		if err != nil {
			t.Fatal(err)
		}
		if id == "holder" {
			if decision.Kind != admission.DecisionGranted {
				t.Fatalf("holder decision = %+v", decision)
			}
			holder = decision.Lease
		} else if decision.Kind != admission.DecisionQueued {
			t.Fatalf("%s decision = %+v", id, decision)
		}
	}
	snapshot := ledger.Snapshot()
	state, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMachineAdmission(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = target.Open(t)
	state, err = st.LoadMachineAdmission(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var restored admission.Snapshot
	if err := json.Unmarshal(state, &restored); err != nil {
		t.Fatal(err)
	}
	ledger, err = admission.Restore(restored, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := ledger.Snapshot(); !reflect.DeepEqual(got, snapshot) {
		t.Fatalf("restored state differs:\ngot %+v\nwant %+v", got, snapshot)
	}
	member := "holder"
	for i, id := range []string{"first", "second"} {
		events, err := ledger.Release(holder.ID, member)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 2 || events[1].Kind != admission.EventPromoted || events[1].RequestID != id {
			t.Fatalf("release %d events = %+v; want %s promoted", i, events, id)
		}
		holder.ID = events[1].Lease
		member = id
	}
}

func TestMachineRunArrivalCommitsWithTicketAndFollowsLocalRunLifetime(t *testing.T) {
	verifyMachineRunArrivals(t, storetest.Open(t))
}

func TestMachineRunArrivalsUpgradeFromSchema57(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	state := []byte(`{"revision":1}`)
	if err := st.SaveMachineAdmission(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	store.RewindToSchema58ForTest(t, st)
	if _, err := st.DB().ExecContext(t.Context(), "DROP TABLE local_machine_run_arrivals"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(t.Context(), storetest.Rebind(st, "UPDATE sparkwing_schema_version SET version=57, baseline_digest=?"), store.SchemaDigestForTest(57)); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, fresh := target.Open(t), storetest.Open(t)
	if got, err := upgraded.LoadMachineAdmission(t.Context()); err != nil || !bytes.Equal(got, state) {
		t.Fatalf("admission state after upgrade = %s, %v; want %s", got, err, state)
	}
	const table = "local_machine_run_arrivals"
	if got, want := tableIndexes(t, upgraded, table), tableIndexes(t, fresh, table); got != want {
		t.Fatalf("arrival indexes differ after upgrade: %s", shapeDiff(got, want))
	}
	verifyMachineRunArrivals(t, upgraded)
}

func verifyMachineRunArrivals(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	tenant := tenantFor(t, st, store.DefaultTeam)
	const local = "same"
	remote := string(wingwire.RemoteRunID("https://origin.test", local))
	if err := tenant.TestOnlySeedRun(ctx, store.Run{RunSummary: runstate.RunSummary{ID: local, Pipeline: "build", Status: "success"}}); err != nil {
		t.Fatal(err)
	}
	first := []byte(`{"revision":2}`)
	if err := st.SaveMachineAdmissionWithArrivals(ctx, first, map[string]uint64{local: 1, remote: 2}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMachineAdmissionWithArrivals(ctx, []byte(`{"revision":3}`), map[string]uint64{"other": 2}); err == nil {
		t.Fatal("two runs received the same arrival ordinal")
	}
	if got, err := st.LoadMachineAdmission(ctx); err != nil || !bytes.Equal(first, got) {
		t.Fatalf("failed admission changed committed state: %s, %v", got, err)
	}
	if _, err := st.DB().ExecContext(ctx, storetest.Rebind(st, `DELETE FROM runs WHERE id=?`), local); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]uint64{local: 0, "other": 0, remote: 2} {
		if got, err := st.MachineRunArrival(ctx, id); err != nil || got != want {
			t.Errorf("arrival of %q = %d, %v; want %d", id, got, err, want)
		}
	}
}
