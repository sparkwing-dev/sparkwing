package store_test

import (
	"maps"
	"strconv"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestAdmissionRunIDsFilterEveryBatchByTenantAndState(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	local := tenantFor(t, st, "local-runs")
	other := tenantFor(t, st, "other-runs")
	seed := func(tenant *store.Tenant, id, status string) {
		t.Helper()
		run := store.Run{RunSummary: runstate.RunSummary{ID: id, Pipeline: "build", Status: status}}
		if err := tenant.TestOnlySeedRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}

	ids := make([]string, 134)
	for i := range ids {
		ids[i] = "run-" + strconv.Itoa(i)
	}
	seed(local, ids[0], "pending")
	seed(local, ids[127], "success")
	seed(local, ids[128], "running")
	seed(local, ids[129], "running")
	seed(other, ids[130], "pending")
	seed(other, ids[131], "failed")

	query := storetest.Rebind(st, "UPDATE runs SET cancel_requested_at=created_at WHERE team=? AND id=?")
	if _, err := st.DB().ExecContext(ctx, query, local.Team(), ids[129]); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		tenant   *store.Tenant
		live     map[string]bool
		terminal map[string]bool
	}{
		{local, map[string]bool{ids[0]: true, ids[128]: true}, map[string]bool{ids[127]: false, ids[129]: true}},
		{other, map[string]bool{ids[130]: true}, map[string]bool{ids[131]: false}},
	} {
		t.Run(string(tc.tenant.Team()), func(t *testing.T) {
			live, err := tc.tenant.LiveRunIDs(ctx, ids)
			if err != nil || !maps.Equal(live, tc.live) {
				t.Errorf("live runs = %v, %v; want %v", live, err, tc.live)
			}
			terminal, err := tc.tenant.TerminalRunIDs(ctx, ids)
			if err != nil || !maps.Equal(terminal, tc.terminal) {
				t.Errorf("terminal runs = %v, %v; want %v", terminal, err, tc.terminal)
			}
		})
	}
}
