package capacity

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

const testCores = 8

func profileTenant(t *testing.T) *store.Tenant {
	t.Helper()
	st, err := teststore.OpenExisting(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return teststore.ForTeam(t, st, store.DefaultTeam)
}

func learned(t *testing.T, tenant *store.Tenant, pipeline string) []store.PipelineProfile {
	t.Helper()
	rows, err := tenant.ListPipelineProfiles(t.Context(), pipeline)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func explain(t *testing.T, tenant *store.Tenant, pipeline string) controllerwire.SizingExplanation {
	t.Helper()
	samples, err := tenant.ProfileSamples(t.Context(), pipeline, "")
	if err != nil {
		t.Fatal(err)
	}
	return Explain(learned(t, tenant, pipeline), samples, testCores)
}

func measure(t *testing.T, tenant *store.Tenant, pipeline string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		if err := tenant.RecordProfileObservation(t.Context(), pipeline, "", store.ProfileObservation{
			Duration:        time.Duration(i) * time.Second,
			PeakCores:       float64(i) * 2,
			SustainedCores:  float64(i),
			PeakMemoryBytes: int64(i) << 20,
			CPUMeasured:     true,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSizingChargesMeasuredSustainedCores(t *testing.T) {
	tenant := profileTenant(t)
	measure(t, tenant, "demo", 10)

	sizing := Sizing(learned(t, tenant, ""), testCores)

	if len(sizing) != 1 {
		t.Fatalf("profiles = %d, want 1: %+v", len(sizing), sizing)
	}
	p := sizing[0]
	if p.Pipeline != "demo" {
		t.Errorf("pipeline = %q", p.Pipeline)
	}
	if p.Rollup.SampleCount != 10 {
		t.Errorf("sample_count = %d, want 10", p.Rollup.SampleCount)
	}
	if p.Charge.Source != string(store.CostSourceMeasured) {
		t.Errorf("source = %q, want measured", p.Charge.Source)
	}
	if p.Charge.CoresBasis != "sustained_p95" {
		t.Errorf("cores_basis = %q, want sustained_p95", p.Charge.CoresBasis)
	}
	if p.Charge.Cores != p.Rollup.SustainedCores {
		t.Errorf("charge cores = %v, sustained = %v", p.Charge.Cores, p.Rollup.SustainedCores)
	}
	if p.Charge.MemoryBytes != p.Rollup.PeakMemoryBytes {
		t.Errorf("charge memory = %d, peak memory = %d", p.Charge.MemoryBytes, p.Rollup.PeakMemoryBytes)
	}
	if p.Charge.Rationale != "measured sustained p95 over 10 runs" {
		t.Errorf("rationale = %q", p.Charge.Rationale)
	}
}

func TestSizingColdStartBeforeEnoughSamples(t *testing.T) {
	tenant := profileTenant(t)
	measure(t, tenant, "fresh", 1)

	sizing := Sizing(learned(t, tenant, ""), testCores)

	p := sizing[0]
	if p.Charge.Source != string(store.CostSourceDefault) {
		t.Fatalf("source = %q, want default under %d samples", p.Charge.Source, MinSamples)
	}
	if p.Charge.Cores != testCores/2 {
		t.Errorf("charge = %v, cold start = %v", p.Charge.Cores, testCores/2)
	}
}

func TestExplainMarksTheSampleThePriceCameFrom(t *testing.T) {
	tenant := profileTenant(t)
	measure(t, tenant, "demo", 10)

	body := explain(t, tenant, "demo")

	if len(body.Samples) != 10 {
		t.Fatalf("samples = %d, want the stored window", len(body.Samples))
	}
	sel := body.Selections.Cores
	if sel.Field != "sustained_cores" {
		t.Errorf("cores selection field = %q", sel.Field)
	}
	if sel.Count != 10 || sel.Rank != 10 {
		t.Errorf("rank %d of %d, want p95 of 10 samples at rank 10", sel.Rank, sel.Count)
	}
	if sel.Index < 0 || sel.Index >= len(body.Samples) {
		t.Fatalf("selected index %d is outside the window", sel.Index)
	}
	if got := body.Samples[sel.Index].SustainedCores; got != sel.Value {
		t.Errorf("marked sample has sustained %v, selection value %v", got, sel.Value)
	}
	if !sel.Matches || sel.Value != body.Sizing.Rollup.SustainedCores {
		t.Errorf("recomputed %v does not reproduce stored %v", sel.Value, body.Sizing.Rollup.SustainedCores)
	}
	mem := body.Selections.Memory
	if !mem.Matches || int64(mem.Value) != body.Sizing.Rollup.PeakMemoryBytes {
		t.Errorf("memory selection %+v does not reproduce stored %d", mem, body.Sizing.Rollup.PeakMemoryBytes)
	}
	if !body.Selections.DurationP50.Matches || !body.Selections.DurationP99.Matches {
		t.Errorf("duration selections do not reproduce the stored percentiles: %+v", body.Selections)
	}
}

func TestExplainChainMarksExactlyOneResolvedStep(t *testing.T) {
	tenant := profileTenant(t)
	measure(t, tenant, "demo", 10)

	body := explain(t, tenant, "demo")

	applied := []string{}
	for _, s := range body.Chain {
		if s.Applied {
			applied = append(applied, s.Step)
		}
	}
	if len(applied) != 1 || applied[0] != "measured" {
		t.Fatalf("applied steps = %v, want exactly the measured rung", applied)
	}
	steps := map[string]controllerwire.SizingStep{}
	for _, s := range body.Chain {
		steps[s.Step] = s
	}
	if steps["pin"].Eligible {
		t.Error("unpinned pipeline reports an eligible pin rung")
	}
	if !steps["cold_start"].Eligible || steps["cold_start"].Cores != body.Constants.ColdStartCores {
		t.Errorf("cold start rung = %+v, want the machine's cold-start charge", steps["cold_start"])
	}
	if !strings.Contains(body.CeilingNote, "does not use it to admit jobs") {
		t.Errorf("note = %q, want it to say admission does not read the estimate", body.CeilingNote)
	}
	if detail := steps["cold_start"].Detail; strings.Contains(detail, "hold capacity") {
		t.Errorf("cold start detail = %q, but an estimate holds no capacity", detail)
	}
}

func TestExplainNodeRowsAccompanyTheRollup(t *testing.T) {
	tenant := profileTenant(t)
	measure(t, tenant, "demo", 4)
	if err := tenant.RecordProfileObservation(t.Context(), "demo", "build", store.ProfileObservation{
		Duration: 5 * time.Second, PeakCores: 3, SustainedCores: 2, PeakMemoryBytes: 1 << 20, CPUMeasured: true,
	}); err != nil {
		t.Fatal(err)
	}

	body := explain(t, tenant, "demo")

	if len(body.Sizing.Jobs) != 1 || body.Sizing.Jobs[0].JobID != "build" {
		t.Fatalf("jobs = %+v, want the build row", body.Sizing.Jobs)
	}
}

func TestExplainAcceptsRepoScopedKeys(t *testing.T) {
	tenant := profileTenant(t)
	measure(t, tenant, "myrepo/ci", 4)

	body := explain(t, tenant, "myrepo/ci")

	if body.Sizing.Pipeline != "myrepo/ci" {
		t.Fatalf("pipeline = %q, want the repo-scoped key", body.Sizing.Pipeline)
	}
}

func TestSizingSeparatesMeasuredZeroFromUnmeasured(t *testing.T) {
	tenant := profileTenant(t)
	idle := store.ProfileObservation{Duration: time.Second, PeakMemoryBytes: 1 << 20, CPUMeasured: true}
	for range MinSamples {
		if err := tenant.RecordProfileObservation(t.Context(), "idle", "", idle); err != nil {
			t.Fatal(err)
		}
	}
	if err := tenant.RecordProfileObservation(t.Context(), "jobs-only", "wait", idle); err != nil {
		t.Fatal(err)
	}
	rows := append(learned(t, tenant, ""), store.PipelineProfile{Pipeline: "obsolete"}, store.PipelineProfile{Pipeline: "obsolete", NodeID: "build"})

	got := map[string]controllerwire.SizingDetail{}
	for _, row := range Sizing(rows, testCores) {
		got[row.Pipeline] = row
	}
	zero := got["idle"]
	if zero.Rollup == nil || zero.Rollup.PeakCores != 0 || zero.Rollup.SampleCount != MinSamples {
		t.Fatalf("measured zero = %+v", zero.Rollup)
	}
	if zero.Charge.Source != string(store.CostSourceMeasured) || zero.Charge.CoresBasis != "sustained_p95" || !zero.Charge.FloorApplied {
		t.Errorf("measured zero is charged %+v, want its sustained figure raised to the floor", zero.Charge)
	}
	if row := got["jobs-only"]; row.Rollup != nil || len(row.Jobs) != 1 {
		t.Errorf("jobs without a rollup = %+v", row)
	}
	if row := got["obsolete"]; row.Rollup != nil || row.Jobs == nil || len(row.Jobs) != 0 || row.Charge.Source != string(store.CostSourceDefault) || row.Charge.FloorApplied {
		t.Errorf("unmeasured rows = %+v", row)
	}
}
