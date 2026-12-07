package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestBatchedPlanJobsMatchSingleJobInsertion(t *testing.T) {
	tenant, request, _ := planFixture(t, runspec.DispatchHost)
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{}}
	requires := [][]string{nil, {"linux"}, {"arm64, linux", "gpu"}}
	const jobs = 300
	for i := range jobs {
		plan.Jobs = append(plan.Jobs, nodewire.JobSpec{ID: fmt.Sprintf("job-%03d", i), Requires: requires[i%len(requires)]})
	}
	var err error
	request.Seal.Plan, err = json.Marshal(testBodyPlan(plan))
	if err != nil {
		t.Fatal(err)
	}
	request.Seal.Resolved.Settings, err = settings.ResolvePlan(settings.PlanInputs{Request: request.Seal.Request, Declarations: request.Seal.Declarations, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.AcceptPlan(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	type stored struct {
		node, requirements, claimContext string
		seq                              int64
		execution                        []byte
	}
	var rows []stored
	cursor, err := tenant.s.db.QueryContext(t.Context(), `SELECT node_id,claim_requirements,claim_context,seq,execution_json FROM nodes WHERE team='a' AND run_id=? ORDER BY seq`, request.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for cursor.Next() {
		var row stored
		if err := cursor.Scan(&row.node, &row.requirements, &row.claimContext, &row.seq, &row.execution); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	if err := errors.Join(cursor.Err(), cursor.Close()); err != nil {
		t.Fatal(err)
	}
	if len(rows) != jobs {
		t.Fatalf("stored %d of %d jobs", len(rows), jobs)
	}
	rewriteSchemaCount(t, tenant.s.db, "claim_contexts", len(requires)+1)
	unchanged := errors.New("roll back the single-job reference")
	err = tenant.s.inTx(t.Context(), func(tx *storeTx) error {
		for i, row := range rows {
			if want := fmt.Sprintf("job-%03d", i); row.node != want || row.seq != int64(i) {
				return fmt.Errorf("position %d holds %s at seq %d, want %s at seq %d", i, row.node, row.seq, want, i)
			}
			requirements, err := persistClaimRequirementsTx(t.Context(), tx, "a", requires[i%len(requires)])
			if err != nil {
				return err
			}
			claimContext, err := persistClaimContextTx(t.Context(), tx, "a", request.RunID, row.node, capability.UnitNode, requirements, row.execution)
			if err != nil {
				return err
			}
			if row.requirements != requirements || row.claimContext != claimContext {
				return fmt.Errorf("%s stored requirements %q context %q, single insertion gives %q and %q", row.node, row.requirements, row.claimContext, requirements, claimContext)
			}
		}
		return unchanged
	})
	if !errors.Is(err, unchanged) {
		t.Fatal(err)
	}
}

func TestBatchedJobInsertionHoldsOneBatchOfEncodings(t *testing.T) {
	labels := make([]string, 64)
	for i := range labels {
		labels[i] = fmt.Sprintf("inherited-%03d-", i) + strings.Repeat("x", 200)
	}
	execution := runspec.JobExecutionSettings{Requires: runspec.Setting[[]string]{Optional: runspec.Optional[[]string]{Set: true, Value: labels}}}
	encoded, err := json.Marshal(execution)
	if err != nil {
		t.Fatal(err)
	}
	peak := func(jobs int) uint64 {
		trace := &StatementTrace{}
		s := OpenTracedSQLiteForTest(t, filepath.Join(t.TempDir(), "state.db"), trace)
		s.runEnvCipher, s.auditDigests = fixtureSecretCipher(t), fixtureSecretCipher(t)
		tenant, request, _ := planFixtureWithInput(t, runspec.DispatchHost, nil, s)
		if _, err := tenant.AcceptPlan(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		rows := make([]runstate.NodeRow, jobs)
		for i := range rows {
			id := fmt.Sprintf("generated-%05d", i)
			rows[i] = runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(request.RunID), NodeID: runspec.NodeID(id)}, Status: runstate.StatusPending, Spec: json.RawMessage(`{"id":"` + id + `"}`), SpecHash: "hash-" + id, Execution: execution}
		}
		var growth uint64
		err := s.inTx(t.Context(), func(tx *storeTx) error {
			base := LiveHeapForTest()
			trace.Take()
			trace.SampleLiveHeap.Store(true)
			trace.Enabled.Store(true)
			err := insertNodesTx(t.Context(), tx, "a", request.RunID, rows, nil)
			trace.Enabled.Store(false)
			live := trace.Take().PeakLiveHeap
			growth = live - min(base, live)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return growth
	}
	small, large := peak(640), peak(5120)
	extraEncodings := uint64(5120-640) * uint64(len(encoded))
	t.Logf("live heap grew %d bytes for 640 jobs and %d for 5,120", small, large)
	if large > small+extraEncodings/4 {
		t.Fatalf("live heap grew %d bytes for 5,120 jobs and %d for 640; 4,480 more encodings of %d bytes would be %d", large, small, len(encoded), extraEncodings)
	}
}
