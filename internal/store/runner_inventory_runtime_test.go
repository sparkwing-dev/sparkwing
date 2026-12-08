package store_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestRunnerInventoryWithSealedAdmissionAndEnrollment(t *testing.T) {
	f := newStoreRecoveryFixture(t, false)
	ctx := t.Context()
	claim, err := f.s.AsOperator().ResolveAuthority(ctx, f.holder.Authority)
	if err != nil || claim.Capability.Parent == nil {
		t.Fatalf("claim authority: %+v %v", claim, err)
	}
	if err := f.s.AsOperator().RecordRunnerPoll(ctx, store.UnitDemand{CapabilityPrefix: claim.Capability.Parent.ID, Labels: []string{"gpu", "name=host", "pool=prod"}}); err != nil {
		t.Fatal(err)
	}
	before, err := f.tenant.ReadRunners(ctx)
	if err != nil || len(before.Runners) != 2 {
		t.Fatalf("enrolled inventory: %+v %v", before, err)
	}
	rows := map[string]int{}
	for i, row := range before.Runners {
		rows[row.Runner.Name] = i
	}
	host, runner := before.Runners[rows["host"]], before.Runners[rows["runner"]]
	if len(host.ActiveJobs) != 0 || !reflect.DeepEqual(runner.ActiveJobs, []string{string(f.ref.RunID) + "/" + string(f.ref.NodeID)}) || !reflect.DeepEqual(runner.Runner.Labels, []string{"gpu"}) || runner.Headroom != nil || host.Headroom != nil {
		t.Fatalf("authority-bound observations: %+v", before)
	}
	if _, err := f.tenant.RenewNodeClaim(ctx, f.ref, f.holder); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tenant.RenewOwner(ctx, f.owner); err != nil {
		t.Fatal(err)
	}
	after, err := f.tenant.ReadRunners(ctx)
	if err != nil || len(after.Runners) != 2 {
		t.Fatalf("renewed inventory: %+v %v", after, err)
	}
	for _, row := range after.Runners {
		old := before.Runners[rows[row.Runner.Name]]
		if row.LastSeen.Before(old.LastSeen) || !reflect.DeepEqual(row.Headroom, old.Headroom) || !reflect.DeepEqual(row.ActiveJobs, old.ActiveJobs) {
			t.Fatalf("renewal changed identity or capacity: old=%+v new=%+v", old, row)
		}
	}
}

func TestRunnerInventoryChecksOnlyLiveEvaluationSources(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		s := target.Open(t)
		ctx := t.Context()
		demand := s.TestOnlyUnitDemand(t)
		demand.CapabilityPrefix = s.TestOnlyLauncher(t)
		s.TestOnlyEvaluations(t, "job", "second")
		for _, id := range []runspec.NodeID{"job", "second"} {
			demand.Target = &store.UnitRef{Kind: capability.UnitEval, RunID: "run", NodeID: id, SourceGeneration: 7}
			claim, err := s.AsOperator().ClaimUnit(ctx, demand)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.AsOperator().ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: claim.Award.CapabilityPrefix}); err != nil {
				t.Fatal(err)
			}
		}
		exec := func(t *testing.T, query string, args ...any) {
			t.Helper()
			if _, err := s.DB().ExecContext(ctx, storetest.Rebind(s, query), args...); err != nil {
				t.Fatal(err)
			}
		}
		runners := tenant(t, s, "a")
		exec(t, `UPDATE nodes SET status='pending',outcome='',finished_at=NULL,ready_at=NULL,expansion='none',spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, []byte("."))
		for _, stats := range []string{"fresh", "analyzed"} {
			t.Run(stats, func(t *testing.T) {
				if stats == "analyzed" {
					for _, table := range []string{"runs", "nodes", "eval_units", "capabilities"} {
						exec(t, "ANALYZE "+table)
					}
				}
				if out, err := runners.ReadRunners(ctx); err == nil || len(out.Runners) != 0 {
					t.Fatalf("invalid approval on a live evaluation returned %+v, %v", out, err)
				}
				exec(t, `UPDATE eval_units SET generation=generation+1 WHERE team='a' AND run_id='run' AND source_node_id='job'`)
				out, err := runners.ReadRunners(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var jobs []string
				for _, row := range out.Runners {
					jobs = append(jobs, row.ActiveJobs...)
				}
				if !slices.Equal(jobs, []string{"run/second"}) {
					t.Fatalf("jobs after stale evaluation: %v", jobs)
				}
				exec(t, `UPDATE eval_units SET generation=generation-1 WHERE team='a' AND run_id='run' AND source_node_id='job'`)
				exec(t, `UPDATE runs SET status='success',finished_at=1 WHERE team='a' AND id='run'`)
				out, err = runners.ReadRunners(ctx)
				if err != nil || len(out.Runners) != 1 || out.Runners[0].Runner.Name != "runner" || len(out.Runners[0].ActiveJobs) != 0 {
					t.Fatalf("completed evaluation changed runner inventory: %+v, %v", out, err)
				}
				exec(t, `UPDATE runs SET status='running',finished_at=NULL WHERE team='a' AND id='run'`)
			})
		}
	})
}
