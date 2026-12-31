package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordProfileObservation_IgnoresLegacySamples(t *testing.T) {
	st, err := Open(t.Context(), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	legacy := `[{"d":19100000000,"c":3.0,"m":0},{"d":19000000000,"c":3.0,"m":0}]`
	if _, err := st.exec(ctx, `
INSERT INTO pipeline_profiles
    (team, pipeline, node_id, p50_duration_ms, p99_duration_ms, peak_cores, peak_memory_bytes, sample_count, updated_at, samples_json)
VALUES (?, ?, '', 19100, 19100, 3.0, 0, 2, ?, ?)`,
		DefaultTeam, "demo", time.Now().UnixNano(), []byte(legacy)); err != nil {
		t.Fatal(err)
	}

	if err := st.defaultTenant().RecordProfileObservation(ctx, "demo", "", ProfileObservation{
		CPUMeasured: true,
		Duration:    10 * time.Second, PeakCores: 3.0,
	}); err != nil {
		t.Fatalf("RecordProfileObservation: %v", err)
	}

	prof, err := st.defaultTenant().GetPipelineProfile(ctx, "demo", "")
	if err != nil || prof == nil {
		t.Fatalf("profile missing: %v", err)
	}
	if prof.SampleCount != 1 {
		t.Errorf("SampleCount = %d, want 1 (legacy samples discarded)", prof.SampleCount)
	}
	if prof.P50Duration != 10*time.Second {
		t.Errorf("P50Duration = %s, want 10s (only the clean observation counts)", prof.P50Duration)
	}
}
