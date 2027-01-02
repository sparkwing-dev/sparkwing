package store_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestProfileObservationRequiresMeasuredCPU(t *testing.T) {
	for _, node := range []string{"", "build"} {
		t.Run(node, func(t *testing.T) {
			st := storetest.Open(t)
			ctx := t.Context()
			measured := store.ProfileObservation{CPUMeasured: true, Duration: time.Second, PeakCores: 2, SustainedCores: 1, PeakMemoryBytes: 100}
			for range 3 {
				if err := tenantFor(t, st, store.DefaultTeam).RecordProfileObservation(ctx, "known", node, measured); err != nil {
					t.Fatal(err)
				}
			}
			before, err := tenantFor(t, st, store.DefaultTeam).GetPipelineProfile(ctx, "known", node)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				unknown := store.ProfileObservation{Duration: 10 * time.Second, PeakCores: 50, SustainedCores: 40, PeakMemoryBytes: 10000}
				if err := tenantFor(t, st, store.DefaultTeam).RecordProfileObservation(ctx, "known", node, unknown); err != nil {
					t.Fatal(err)
				}
				after, err := tenantFor(t, st, store.DefaultTeam).GetPipelineProfile(ctx, "known", node)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatalf("unknown observation changed profile : before=%+v after=%+v", before, after)
				}
			}
		})
	}
}

func TestUnknownObservationsCannotEnterLaterMeasuredWindow(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	unknown := store.ProfileObservation{Duration: 10 * time.Second, PeakCores: 50, PeakMemoryBytes: 10000}
	for range 3 {
		if err := tenantFor(t, st, store.DefaultTeam).RecordProfileObservation(ctx, "fresh", "", unknown); err != nil {
			t.Fatal(err)
		}
	}
	if p, err := tenantFor(t, st, store.DefaultTeam).GetPipelineProfile(ctx, "fresh", ""); err != nil || p != nil {
		t.Fatalf("unknown observations created profile: %+v,%v", p, err)
	}
	if err := tenantFor(t, st, store.DefaultTeam).RecordProfileObservation(ctx, "fresh", "", store.ProfileObservation{CPUMeasured: true, Duration: time.Second, PeakMemoryBytes: 100}); err != nil {
		t.Fatal(err)
	}
	p, err := tenantFor(t, st, store.DefaultTeam).GetPipelineProfile(ctx, "fresh", "")
	if err != nil || p == nil || p.SampleCount != 1 || !p.CPUMeasured || p.PeakCores != 0 || p.PeakMemoryBytes != 100 || p.P50Duration != time.Second || p.PrevPeakCores != 0 || p.PrevPeakMemoryBytes != 0 {
		t.Fatalf("unknown observation entered measured window: %+v,%v", p, err)
	}
}
