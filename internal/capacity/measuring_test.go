package capacity

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func TestResolve_GraduatedUsesMeasuredPeak(t *testing.T) {
	prof := &store.PipelineProfile{
		PeakCores:   4,
		SampleCount: MinSamples,
		CPUMeasured: true,
	}
	got := Resolve(prof, 32)
	if got.Source != store.CostSourceMeasured {
		t.Fatalf("Source = %q, want measured", got.Source)
	}
	if got.Cores != 4 {
		t.Errorf("Cores = %v, want 4 (measured peak)", got.Cores)
	}
}

func TestResolve_NoEvidenceKeepsColdStartDefault(t *testing.T) {
	prof := &store.PipelineProfile{
		SampleCount: 1,
		CPUMeasured: true,
	}
	got := Resolve(prof, 8)
	if got.Source != store.CostSourceDefault {
		t.Fatalf("Source = %q, want default", got.Source)
	}
	if got.Cores != coldStartCores(8) {
		t.Errorf("Cores = %v, want %v (half machine)", got.Cores, coldStartCores(8))
	}
}
