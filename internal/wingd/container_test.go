package wingd

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCgroupV2(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "0::/\n")
	base := filepath.Join(root, "sys", "fs", "cgroup")
	for name, body := range files {
		if body == "" {
			continue
		}
		mustWrite(t, filepath.Join(base, name), body)
	}
	return root
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestParseCPUMax(t *testing.T) {
	tests := []struct {
		in    string
		cores float64
		ok    bool
	}{
		{"600000 100000", 6, true},
		{"50000 100000", 0.5, true},
		{"200000 100000\n", 2, true},
		{"max 100000", 0, false},
		{"", 0, false},
		{"garbage", 0, false},
	}
	for _, tc := range tests {
		cores, ok := parseCPUMax(tc.in)
		if ok != tc.ok || cores != tc.cores {
			t.Errorf("parseCPUMax(%q) = %v,%v want %v,%v", tc.in, cores, ok, tc.cores, tc.ok)
		}
	}
}

func TestParseCpuset(t *testing.T) {
	tests := []struct {
		in    string
		count int
		ok    bool
	}{
		{"0-3", 4, true},
		{"0-3,6", 5, true},
		{"2", 1, true},
		{"0,2,4", 3, true},
		{"0-1,4-7", 6, true},
		{"", 0, false},
		{"3-1", 0, false},
		{"garbage", 0, false},
	}
	for _, tc := range tests {
		n, ok := parseCpuset(tc.in)
		if ok != tc.ok || n != tc.count {
			t.Errorf("parseCpuset(%q) = %d,%v want %d,%v", tc.in, n, ok, tc.count, tc.ok)
		}
	}
}

func TestParseMemMax(t *testing.T) {
	tests := []struct {
		in    string
		bytes uint64
		ok    bool
	}{
		{"6442450944", 6 << 30, true},
		{"6442450944\n", 6 << 30, true},
		{"max", 0, false},
		{"", 0, false},
		{"9223372036854771712", 0, false},
	}
	for _, tc := range tests {
		b, ok := parseMemMax(tc.in)
		if ok != tc.ok || b != tc.bytes {
			t.Errorf("parseMemMax(%q) = %d,%v want %d,%v", tc.in, b, ok, tc.bytes, tc.ok)
		}
	}
}

func TestContainerSensor_CapacityLimits_V2(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"cpu.max":    "600000 100000",
		"memory.max": "6442450944",
	})
	cores, mem, err := newContainerSensor(root).capacityLimits()
	if err != nil || cores != 6 || mem != 6<<30 {
		t.Fatalf("capacityLimits = %v,%d want 6,%d", cores, mem, uint64(6)<<30)
	}
}

func TestContainerSensor_CapacityLimits_Unlimited(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"cpu.max":    "max 100000",
		"memory.max": "max",
	})
	cores, mem, err := newContainerSensor(root).capacityLimits()
	if err != nil || cores != 0 || mem != 0 {
		t.Fatalf("capacityLimits = %v,%d want 0,0 (unlimited)", cores, mem)
	}
}

func TestContainerSensor_CapacityLimits_NoCgroup(t *testing.T) {
	cores, mem, err := newContainerSensor(t.TempDir()).capacityLimits()
	if err != nil || cores != 0 || mem != 0 {
		t.Fatalf("capacityLimits = %v,%d want 0,0 (absent)", cores, mem)
	}
}

func TestContainerSensor_CapacityLimits_NestedPath(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "0::/system.slice/run.scope\n")
	dir := filepath.Join(root, "sys", "fs", "cgroup", "system.slice", "run.scope")
	mustWrite(t, filepath.Join(dir, "cpu.max"), "400000 100000")
	mustWrite(t, filepath.Join(dir, "memory.max"), "max")
	cores, mem, err := newContainerSensor(root).capacityLimits()
	if err != nil || cores != 4 || mem != 0 {
		t.Fatalf("capacityLimits = %v,%d want 4,0", cores, mem)
	}
}

func TestContainerSensor_CapacityLimits_V1Fallback(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"),
		"5:memory:/docker/abc\n4:cpu,cpuacct:/docker/abc\n")
	memDir := filepath.Join(root, "sys", "fs", "cgroup", "memory", "docker", "abc")
	mustWrite(t, filepath.Join(memDir, "memory.limit_in_bytes"), "3221225472")
	cpuDir := filepath.Join(root, "sys", "fs", "cgroup", "cpu,cpuacct", "docker", "abc")
	mustWrite(t, filepath.Join(cpuDir, "cpu.cfs_quota_us"), "300000")
	mustWrite(t, filepath.Join(cpuDir, "cpu.cfs_period_us"), "100000")
	cores, mem, err := newContainerSensor(root).capacityLimits()
	if err != nil || cores != 3 || mem != 3<<30 {
		t.Fatalf("v1 capacityLimits = %v,%d want 3,%d", cores, mem, uint64(3)<<30)
	}
}

func TestContainerSensor_Apply_ClampsBelowHost(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"cpu.max":        "600000 100000",
		"memory.max":     "6442450944",
		"memory.current": "2147483648",
	})
	host := HostStat{TotalCores: 24, TotalMemoryBytes: 24 << 30, LoadAverage: 3, FreeMemoryBytes: 20 << 30}
	got := applyLimits(t, newContainerSensor(root), host)
	if got.TotalCores != 6 {
		t.Errorf("TotalCores = %v want 6", got.TotalCores)
	}
	if got.TotalMemoryBytes != 6<<30 {
		t.Errorf("TotalMemoryBytes = %d want %d", got.TotalMemoryBytes, uint64(6)<<30)
	}
	if want := uint64(6<<30) - uint64(2<<30); got.FreeMemoryBytes != want {
		t.Errorf("FreeMemoryBytes = %d want %d (max - current)", got.FreeMemoryBytes, want)
	}
}

func TestContainerSensor_Apply_CountsReclaimableFileCacheAsFree(t *testing.T) {
	const gib = 1 << 30
	for name, tc := range map[string]struct {
		stat     string
		wantFree uint64
	}{
		"inactive file cache":    {"anon 1073741824\nfile 3221225472\nactive_file 1073741824\ninactive_file 2147483648\n", 4 * gib},
		"no statistics":          {"", 2 * gib},
		"unreadable statistics":  {"inactive_file lots\n", 2 * gib},
		"cache above the total":  {"inactive_file 8589934592\n", 6 * gib},
		"only active file cache": {"active_file 1073741824\n", 2 * gib},
	} {
		t.Run(name, func(t *testing.T) {
			root := writeCgroupV2(t, map[string]string{"memory.max": "6442450944", "memory.current": "4294967296", "memory.stat": tc.stat})
			got := applyLimits(t, newContainerSensor(root), HostStat{TotalCores: 8, TotalMemoryBytes: 24 * gib, FreeMemoryBytes: 20 * gib})
			if !got.MemoryMeasured || got.FreeMemoryBytes != tc.wantFree {
				t.Fatalf("free = %d, measured %t, want %d", got.FreeMemoryBytes, got.MemoryMeasured, tc.wantFree)
			}
		})
	}
}

func TestContainerSensor_Apply_UnlimitedLeavesHost(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"cpu.max":    "max 100000",
		"memory.max": "max",
	})
	host := HostStat{TotalCores: 8, TotalMemoryBytes: 8 << 30, LoadAverage: 2, FreeMemoryBytes: 5 << 30}
	got := applyLimits(t, newContainerSensor(root), host)
	if got != host {
		t.Fatalf("apply with unlimited cgroup = %+v want %+v (unchanged)", got, host)
	}
}

func TestContainerSensor_Apply_LargerLimitLeavesHost(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"cpu.max":    "3200000 100000",
		"memory.max": "34359738368",
	})
	host := HostStat{TotalCores: 8, TotalMemoryBytes: 8 << 30, LoadAverage: 1, FreeMemoryBytes: 6 << 30}
	got := applyLimits(t, newContainerSensor(root), host)
	if got != host {
		t.Fatalf("apply with over-host cgroup = %+v want %+v (unchanged)", got, host)
	}
}

func TestContainerSensor_Apply_CPUUsageRate(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"cpu.max":    "600000 100000",
		"memory.max": "6442450944",
		"cpu.stat":   "usage_usec 1000000\n",
	})
	s := newContainerSensor(root)
	base := time.Unix(0, 0)
	s.now = func() time.Time { return base }
	host := HostStat{TotalCores: 24, TotalMemoryBytes: 24 << 30, LoadAverage: 20}
	first := applyLimits(t, s, host)
	if first.LoadAverage != 20 {
		t.Fatalf("first apply LoadAverage = %v want host 20 (no baseline)", first.LoadAverage)
	}
	mustWrite(t, filepath.Join(root, "sys", "fs", "cgroup", "cpu.stat"), "usage_usec 5000000\n")
	s.now = func() time.Time { return base.Add(2 * time.Second) }
	second := applyLimits(t, s, host)
	if second.LoadAverage != 2 {
		t.Fatalf("second apply LoadAverage = %v want 2 cores (4s cpu over 2s wall)", second.LoadAverage)
	}
}

func TestContainerSensor_Nil(t *testing.T) {
	var s *containerSensor
	host := HostStat{TotalCores: 8, TotalMemoryBytes: 8 << 30}
	if got := applyLimits(t, s, host); got != host {
		t.Errorf("nil sensor apply = %+v want %+v", got, host)
	}
	if cores, mem, err := s.capacityLimits(); err != nil || cores != 0 || mem != 0 {
		t.Errorf("nil sensor capacityLimits = %v,%d want 0,0", cores, mem)
	}
}

func TestContainerSensorFor_Gate(t *testing.T) {
	if s := containerSensorFor(Config{Sampler: fakeHostSampler{}}); s != nil {
		t.Error("injected sampler without ContainerRoot should disable detection")
	}
	if s := containerSensorFor(Config{}); s == nil {
		t.Error("real platform sampler (nil Sampler) should enable detection")
	}
	if s := containerSensorFor(Config{Sampler: fakeHostSampler{}, ContainerRoot: t.TempDir()}); s == nil {
		t.Error("explicit ContainerRoot should enable detection")
	}
}

func applyLimits(t *testing.T, s *containerSensor, stat HostStat) HostStat {
	t.Helper()
	got, err := s.apply(stat)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

type fakeHostSampler struct{}

func (fakeHostSampler) Sample() (HostStat, error) { return HostStat{}, nil }

func TestContainerSensor_ArbitratedCoresIsTheSmallerOfTheTwo(t *testing.T) {
	limited := newContainerSensor(writeCgroupV2(t, map[string]string{"cpu.max": "600000 100000"}))
	unlimited := newContainerSensor(writeCgroupV2(t, map[string]string{"cpu.max": "max 100000"}))

	if cores := limited.arbitratedCores(24); cores != 6 {
		t.Errorf("arbitratedCores under a six-core limit on a 24-core machine = %v; want 6, because admission hands out the limit and a bound above it admits against CPU nobody can grant",
			cores)
	}
	if cores := limited.arbitratedCores(4); cores != 4 {
		t.Errorf("arbitratedCores under a six-core limit on a four-core machine = %v; want 4, because a limit above the machine's capacity does not create cores",
			cores)
	}
	if cores := unlimited.arbitratedCores(24); cores != 24 {
		t.Errorf("arbitratedCores with no limit = %v; want the machine's 24", cores)
	}
	if cores := (*containerSensor)(nil).arbitratedCores(24); cores != 24 {
		t.Errorf("arbitratedCores with no sensor = %v; want the machine's 24", cores)
	}
}

// A service under a systemd slice inherits the slice's limits, which sit on an
// ancestor of the process's own cgroup rather than on its leaf.
func TestContainerSensor_CapacityLimits_ReadsTheCgroupAncestry(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"sparkwing.slice/cpu.max":                      "200000 100000",
		"sparkwing.slice/memory.max":                   "1073741824",
		"sparkwing.slice/agent.service/cpu.max":        "max 100000",
		"sparkwing.slice/agent.service/memory.max":     "max",
		"sparkwing.slice/agent.service/cgroup.threads": "1",
	})
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "0::/sparkwing.slice/agent.service\n")
	cores, mem, err := newContainerSensor(root).capacityLimits()
	if err != nil || cores != 2 || mem != 1<<30 {
		t.Fatalf("capacityLimits = %v,%d want the slice's 2,%d", cores, mem, uint64(1)<<30)
	}
}

func TestContainerSensor_Apply_CountsSiblingsUnderAnAncestorLimit(t *testing.T) {
	const gib = 1 << 30
	root := writeCgroupV2(t, map[string]string{
		"ci.slice/cpu.max":                          "400000 100000",
		"ci.slice/cpu.stat":                         "usage_usec 1000000\n",
		"ci.slice/memory.max":                       "8589934592",
		"ci.slice/memory.current":                   "7516192768",
		"ci.slice/memory.stat":                      "inactive_file 1073741824\n",
		"ci.slice/sparkwing.service/cpu.max":        "max 100000",
		"ci.slice/sparkwing.service/cpu.stat":       "usage_usec 0\n",
		"ci.slice/sparkwing.service/memory.max":     "max",
		"ci.slice/sparkwing.service/memory.current": "1073741824",
	})
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "0::/ci.slice/sparkwing.service\n")
	s := newContainerSensor(root)
	base := time.Unix(0, 0)
	s.now = func() time.Time { return base }
	host := HostStat{TotalCores: 24, TotalMemoryBytes: 64 * gib, FreeMemoryBytes: 60 * gib}
	if got := applyLimits(t, s, host); got.TotalMemoryBytes != 8*gib || got.FreeMemoryBytes != 2*gib {
		t.Fatalf("free = %d of %d, want 2 GiB: the slice uses 6 GiB of its 8 GiB beyond reclaimable cache", got.FreeMemoryBytes, got.TotalMemoryBytes)
	}
	mustWrite(t, filepath.Join(root, "sys", "fs", "cgroup", "ci.slice", "cpu.stat"), "usage_usec 7000000\n")
	s.now = func() time.Time { return base.Add(2 * time.Second) }
	if got := applyLimits(t, s, host); !got.LoadMeasured || got.LoadAverage != 3 {
		t.Fatalf("load = %v, measured %t, want the slice's 3 cores", got.LoadAverage, got.LoadMeasured)
	}
}

func TestContainerSensor_Apply_FreeMemoryIsTheTightestLimits(t *testing.T) {
	const gib = 1 << 30
	root := writeCgroupV2(t, map[string]string{
		"ci.slice/memory.max":                       "8589934592",
		"ci.slice/memory.current":                   "7516192768",
		"ci.slice/sparkwing.service/memory.max":     "4294967296",
		"ci.slice/sparkwing.service/memory.current": "1073741824",
	})
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "0::/ci.slice/sparkwing.service\n")
	got := applyLimits(t, newContainerSensor(root), HostStat{TotalCores: 24, TotalMemoryBytes: 64 * gib, FreeMemoryBytes: 60 * gib})
	if got.TotalMemoryBytes != 4*gib || got.FreeMemoryBytes != gib {
		t.Fatalf("free = %d of %d, want 1 GiB of 4 GiB: the slice has 1 GiB left even though the service has 3", got.FreeMemoryBytes, got.TotalMemoryBytes)
	}
}

func TestContainerSensor_Apply_LoadIsMeasuredAgainstTheCapWithLeastLeft(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		busy  map[string]int
		total float64
		load  float64
	}{
		"pinned slice": {map[string]string{
			"cpuset.cpus.effective":                            "0-23",
			"ci.slice/cpuset.cpus.effective":                   "0-3",
			"ci.slice/sparkwing.service/cpuset.cpus.effective": "0-3",
		}, map[string]int{"": 3, "ci.slice": 3}, 4, 3},
		"idle slice on a busy host": {map[string]string{
			"cpuset.cpus.effective":          "0-23",
			"ci.slice/cpuset.cpus.effective": "0-3",
		}, map[string]int{"": 23}, 4, 3},
		"service capped inside a busy slice": {map[string]string{
			"ci.slice/cpu.max":                   "400000 100000",
			"ci.slice/sparkwing.service/cpu.max": "200000 100000",
		}, map[string]int{"": 3, "ci.slice": 3}, 2, 1},
	} {
		t.Run(name, func(t *testing.T) {
			tc.files["cpu.stat"] = "usage_usec 0\n"
			tc.files["ci.slice/cpu.stat"] = "usage_usec 0\n"
			tc.files["ci.slice/sparkwing.service/cpu.stat"] = "usage_usec 0\n"
			root := writeCgroupV2(t, tc.files)
			mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "0::/ci.slice/sparkwing.service\n")
			s := newContainerSensor(root)
			base := time.Unix(0, 0)
			s.now = func() time.Time { return base }
			applyLimits(t, s, HostStat{TotalCores: 24})
			for dir, cores := range tc.busy {
				mustWrite(t, filepath.Join(root, "sys", "fs", "cgroup", dir, "cpu.stat"), fmt.Sprintf("usage_usec %d\n", cores*2_000_000))
			}
			s.now = func() time.Time { return base.Add(2 * time.Second) }
			if got := applyLimits(t, s, HostStat{TotalCores: 24}); !got.LoadMeasured || got.TotalCores != tc.total || got.LoadAverage != tc.load {
				t.Fatalf("load = %v of %v, measured %t, want %v of %v", got.LoadAverage, got.TotalCores, got.LoadMeasured, tc.load, tc.total)
			}
		})
	}
}

func TestContainerSensor_Apply_ANewCapIsMeasuredFromItsFirstSample(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{
		"ci.slice/cpu.max":                    "800000 100000",
		"ci.slice/cpu.stat":                   "usage_usec 0\n",
		"ci.slice/sparkwing.service/cpu.stat": "usage_usec 0\n",
	})
	mustWrite(t, filepath.Join(root, "proc", "self", "cgroup"), "0::/ci.slice/sparkwing.service\n")
	s := newContainerSensor(root)
	base := time.Unix(0, 0)
	s.now = func() time.Time { return base }
	applyLimits(t, s, HostStat{TotalCores: 24})
	slice := filepath.Join(root, "sys", "fs", "cgroup", "ci.slice")
	mustWrite(t, filepath.Join(slice, "sparkwing.service", "cpu.max"), "400000 100000\n")
	for _, dir := range []string{"", "sparkwing.service"} {
		mustWrite(t, filepath.Join(slice, dir, "cpu.stat"), "usage_usec 6000000\n")
	}
	s.now = func() time.Time { return base.Add(2 * time.Second) }
	if got := applyLimits(t, s, HostStat{TotalCores: 24}); got.TotalCores != 4 || got.LoadAverage != 3 {
		t.Fatalf("load = %v of %v, want 3 of the new cap's 4", got.LoadAverage, got.TotalCores)
	}
}
