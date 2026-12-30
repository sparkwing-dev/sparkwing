package controller

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestFoldRunProfilesPartialSamplesRaiseOnly(t *testing.T) {
	cases := []struct {
		name      string
		marker    store.MetricKind
		cores     int64
		memory    int64
		wantCount int
		wantCores float64
		wantMem   int64
	}{
		{"partial above raises", store.MetricPartial, 2000, 2000, 1, 2, 2000},
		{"partial below leaves the profile", store.MetricPartial, 500, 500, 1, 1, 1000},
		{"unknown stays excluded", store.MetricUnknown, 2000, 2000, 1, 1, 1000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := st.Close(); err != nil {
					t.Error(err)
				}
			})
			ctx := t.Context()
			start := time.Now().Add(-time.Minute)
			if err := teststore.SeedRun(st, ctx, store.DefaultTeam, store.Run{RunSummary: runstate.RunSummary{ID: "partial", Pipeline: "demo", Status: "running", StartedAt: start}}); err != nil {
				t.Fatal(err)
			}
			if err := teststore.SeedNode(st, ctx, store.Node{RunID: "partial", NodeID: "build", Status: "running", StartedAt: &start}); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"build", ""} {
				if err := teststore.ForTeam(t, st, store.DefaultTeam).RecordProfileObservation(ctx, "demo", id, store.ProfileObservation{CPUMeasured: true, Duration: time.Minute, PeakCores: 1, SustainedCores: 1, PeakMemoryBytes: 1000}); err != nil {
					t.Fatal(err)
				}
			}
			for i, sample := range []store.MetricSample{
				{Kind: store.MetricInterval, TS: start, CPUMillicores: tc.cores, MemoryBytes: tc.memory},
				{Kind: store.MetricInterval, TS: start.Add(2 * time.Second), CPUMillicores: tc.cores, MemoryBytes: tc.memory},
				{Kind: tc.marker, TS: start.Add(4 * time.Second)},
			} {
				if err := teststore.SeedMetric(teststore.SQL(t, st), ctx, "partial", "build", sample); err != nil {
					t.Fatalf("sample %d: %v", i, err)
				}
			}
			if err := teststore.SeedNodeFinish(st, ctx, store.DefaultTeam, runspec.NodeRef{RunID: "partial", NodeID: "build"}, runstate.NodeResult{Outcome: runstate.NodeState("success"), MaskedError: ""}); err != nil {
				t.Fatal(err)
			}
			if err := teststore.SeedRunFinish(st, ctx, store.DefaultTeam, "partial", "success", ""); err != nil {
				t.Fatal(err)
			}
			tenant := teststore.ForTeam(t, st, store.DefaultTeam)
			run, err := tenant.GetRun(ctx, "partial")
			if err != nil {
				t.Fatal(err)
			}
			foldProfilesForTest(t, tenant, run)
			for _, id := range []string{"build", ""} {
				p, err := tenant.GetPipelineProfile(ctx, "demo", id)
				if err != nil {
					t.Fatal(err)
				}
				if p == nil || p.SampleCount != tc.wantCount || p.PeakCores != tc.wantCores || p.PeakMemoryBytes != tc.wantMem {
					t.Fatalf("profile %q = %+v, want count %d cores %v memory %d", id, p, tc.wantCount, tc.wantCores, tc.wantMem)
				}
			}
		})
	}
}

func TestJobDurationRunsFromStartToFinish(t *testing.T) {
	st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	start := time.Now().Add(-time.Minute)
	if err := teststore.SeedRun(st, ctx, store.DefaultTeam, store.Run{RunSummary: runstate.RunSummary{ID: "timed", Pipeline: "demo", Status: "running", StartedAt: start}}); err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedNode(st, ctx, store.Node{RunID: "timed", NodeID: "build", Status: "running", StartedAt: &start}); err != nil {
		t.Fatal(err)
	}
	for _, after := range []time.Duration{5 * time.Second, 6 * time.Second} {
		if err := teststore.SeedMetric(teststore.SQL(t, st), ctx, "timed", "build", store.MetricSample{Kind: store.MetricInterval, TS: start.Add(after), CPUMillicores: 1000, MemoryBytes: 1000}); err != nil {
			t.Fatal(err)
		}
	}
	if err := teststore.SeedNodeFinish(st, ctx, store.DefaultTeam, runspec.NodeRef{RunID: "timed", NodeID: "build"}, runstate.NodeResult{Outcome: runstate.NodeState("success")}); err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedRunFinish(st, ctx, store.DefaultTeam, "timed", "success", ""); err != nil {
		t.Fatal(err)
	}
	tenant := teststore.ForTeam(t, st, store.DefaultTeam)
	run, err := tenant.GetRun(ctx, "timed")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := tenant.ListNodes(ctx, "timed")
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].StartedAt == nil || nodes[0].FinishedAt == nil {
		t.Fatalf("the job has no recorded start and finish: %+v", nodes)
	}
	foldProfilesForTest(t, tenant, run)
	profile, err := tenant.GetPipelineProfile(ctx, "demo", "build")
	if err != nil {
		t.Fatal(err)
	}
	want := nodes[0].FinishedAt.Sub(*nodes[0].StartedAt).Truncate(time.Millisecond)
	if profile == nil || profile.P50Duration != want {
		t.Fatalf("profile = %+v, want a job duration of %s", profile, want)
	}
}

func TestFoldRunProfilesSeparateSustainedCoresFromThePeak(t *testing.T) {
	cases := []struct {
		name            string
		millicores      []int64
		peak, sustained float64
	}{
		{"a burst above steady work", []int64{0, 0, 0, 0, 2000, 2000, 2000, 2000, 2000, 3000}, 3, 2},
		{"a burst in an idle job keeps its mean", []int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 4000}, 4, 0.4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := st.Close(); err != nil {
					t.Error(err)
				}
			})
			ctx := t.Context()
			start := time.Now().Add(-time.Minute)
			if err := teststore.SeedRun(st, ctx, store.DefaultTeam, store.Run{RunSummary: runstate.RunSummary{ID: "burst", Pipeline: "demo", Status: "running", StartedAt: start}}); err != nil {
				t.Fatal(err)
			}
			if err := teststore.SeedNode(st, ctx, store.Node{RunID: "burst", NodeID: "build", Status: "running", StartedAt: &start}); err != nil {
				t.Fatal(err)
			}
			for i, cores := range tc.millicores {
				sample := store.MetricSample{Kind: store.MetricInterval, TS: start.Add(time.Duration(i) * time.Second), CPUMillicores: cores, MemoryBytes: 1000}
				if err := teststore.SeedMetric(teststore.SQL(t, st), ctx, "burst", "build", sample); err != nil {
					t.Fatal(err)
				}
			}
			if err := teststore.SeedNodeFinish(st, ctx, store.DefaultTeam, runspec.NodeRef{RunID: "burst", NodeID: "build"}, runstate.NodeResult{Outcome: runstate.NodeState("success")}); err != nil {
				t.Fatal(err)
			}
			if err := teststore.SeedRunFinish(st, ctx, store.DefaultTeam, "burst", "success", ""); err != nil {
				t.Fatal(err)
			}
			tenant := teststore.ForTeam(t, st, store.DefaultTeam)
			run, err := tenant.GetRun(ctx, "burst")
			if err != nil {
				t.Fatal(err)
			}
			foldProfilesForTest(t, tenant, run)
			for _, id := range []string{"build", ""} {
				p, err := tenant.GetPipelineProfile(ctx, "demo", id)
				if err != nil {
					t.Fatal(err)
				}
				if p == nil || p.PeakCores != tc.peak || p.SustainedCores != tc.sustained {
					t.Errorf("profile %q = %+v, want peak %v and sustained %v", id, p, tc.peak, tc.sustained)
				}
			}
		})
	}
}

func foldProfilesForTest(t *testing.T, tenant *store.Tenant, run *store.Run) {
	t.Helper()
	observations, err := runProfileObservations(t.Context(), tenant, run)
	if err != nil {
		t.Fatal(err)
	}
	for node, observation := range observations {
		if err := tenant.RecordProfileObservation(t.Context(), run.Pipeline, node, observation); err != nil {
			t.Fatal(err)
		}
	}
}
