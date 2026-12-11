package wingd

import (
	"path/filepath"
	"testing"
	"time"
)

func TestQuotaPressureEnclosesEveryPlacementOfOwnedWork(t *testing.T) {
	const host, quota = 8, 3
	for ownedHere := 0; ownedHere <= quota; ownedHere++ {
		for outsideHere := 0; outsideHere <= quota-ownedHere; outsideHere++ {
			for ownedElsewhere := 0; ownedElsewhere <= host-quota; ownedElsewhere++ {
				for outsideElsewhere := 0; outsideElsewhere <= host-quota-ownedElsewhere; outsideElsewhere++ {
					busy := float64(ownedHere + outsideHere + ownedElsewhere + outsideElsewhere)
					external := float64(outsideHere + outsideElsewhere)
					s := cpuScopeReading{host: host, limits: []cpuLimitReading{{quota, float64(ownedHere + outsideHere), true}}}
					lo, hi := s.externalBounds(quota, busy, external, external)
					actual := float64(outsideHere)
					if lo > actual || hi < actual || hi > quota || lo < 0 {
						t.Fatalf("host busy %.0f, external %.0f, group %+v: actual %.0f outside [%.0f, %.0f]", busy, external, s.limits, actual, lo, hi)
					}
				}
			}
		}
	}
}

func TestQuotaTimeExceedingHostTicksRemainsUnresolved(t *testing.T) {
	s := cpuScopeReading{host: 7, limits: []cpuLimitReading{{.5, .495, true}}}
	lo, hi := s.externalBounds(.5, .376, .376, .376)
	if lo != 0 || hi != .495 {
		t.Fatalf("external bounds [%v, %v], want [0, .495]", lo, hi)
	}
}

func TestQuotaCounterIncludesSiblingsUnderAnAncestorLimit(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"parent/cpu.max": "300000 100000", "parent/cpu.stat": "usage_usec 1000000",
		"parent/job/cpu.max": "200000 100000", "parent/job/cpu.stat": "usage_usec 1000000",
	})
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "0::/parent/job\n")
	s := newContainerSensor(root)
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	stat := HostStat{TotalCores: 8, BusyCores: 5, CPUMeasured: true}
	s.apply(stat)
	now = now.Add(time.Second)
	mustWrite(t, filepath.Join(root, "sys", "fs", "cgroup", "parent", "cpu.stat"), "usage_usec 3500000")
	got := s.apply(stat)
	lo, hi := got.scopedCPU.externalBounds(got.TotalCores, 5, 5, 5)
	if got.TotalCores != 2 || lo != 1.5 || hi != 1.5 {
		t.Fatalf("capacity %.3f, external [%.3f, %.3f], want 0.5 cores free", got.TotalCores, lo, hi)
	}
}

func TestCPUSetUsesOnlyItsProcessorCounters(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{"cpuset.cpus.effective": "1,3"})
	s := newContainerSensor(root)
	counters := filepath.Join(root, "proc", "stat")
	mustWrite(t, counters, "cpu1 2 0 0 10 0 0 0 0\ncpu3 2 0 0 10 0 0 0 0\n")
	stat := HostStat{TotalCores: 8, BusyCores: 5, CPUMeasured: true}
	s.apply(stat)
	mustWrite(t, counters, "cpu0 999 0 0 0 0 0 0 0\ncpu1 5 0 0 12 0 0 0 0\ncpu3 3 0 0 14 0 0 0 0\n")
	got := s.apply(stat)
	_, high := got.scopedCPU.externalBounds(got.TotalCores, 5, 5, 5)
	if got.TotalCores != 2 || high != .8 {
		t.Fatalf("cpuset capacity %.3f, external %.3f; want 2 and 0.8", got.TotalCores, high)
	}
}

func TestCgroupV1QuotaUsesNanosecondsAndResetsMissingCounters(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "4:cpu,cpuacct:/slice/job\n")
	dir := filepath.Join(root, "sys", "fs", "cgroup", "cpu,cpuacct", "slice")
	mustWrite(t, filepath.Join(dir, "cpu.cfs_quota_us"), "200000")
	mustWrite(t, filepath.Join(dir, "cpu.cfs_period_us"), "100000")
	s := newContainerSensor(root)
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	for i, counter := range []string{"1000000000", "1500000000", "unreadable", "2000000000", "2300000000"} {
		mustWrite(t, filepath.Join(dir, "cpuacct.usage"), counter)
		got := s.apply(HostStat{TotalCores: 8, BusyCores: 5})
		_, upper := got.scopedCPU.externalBounds(got.TotalCores, 5, 5, 5)
		want := []float64{2, .5, 2, 2, .3}[i]
		if upper != want {
			t.Fatalf("sample %d has %.3f unresolved or external cores, want %.3f", i, upper, want)
		}
		now = now.Add(time.Second)
	}
}

func TestCPUAllocationChangeReplacesPressureFromThePriorMask(t *testing.T) {
	d := newHeadroomDaemon(t, 2, 0.2)
	d.cfg.Budget.Cores = 2
	for _, sample := range []struct {
		mask          string
		cores, busy   float64
		wantAvailable int64
	}{
		{"0-3", 4, 3, 200},
		{"4-7", 4, 0, 2000},
		{"4-6", 3, 0, 2000},
	} {
		stat := attributionHost(sample.cores, sample.busy)
		stat.cpuAffinity = sample.mask
		d.applyCapacity(stat)
		d.applyHeadroomSample(stat, nil, true)
		got := d.ledger.Snapshot()
		if d.machineCores != sample.cores || got.TotalMilliCores != 2000 || got.Available.MilliCores != sample.wantAvailable {
			t.Fatalf("mask %s: machine %.3f, budget %d, available %d; want %.3f, 2000, %d", sample.mask, d.machineCores, got.TotalMilliCores, got.Available.MilliCores, sample.cores, sample.wantAvailable)
		}
	}
}
