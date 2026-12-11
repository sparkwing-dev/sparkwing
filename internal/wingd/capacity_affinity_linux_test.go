package wingd

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
)

func TestMachineCapacityFollowsLiveAffinityAndQuota(t *testing.T) {
	const helper = "SPARKWING_TEST_AFFINITY_CPUS"
	if cpus, ok := os.LookupEnv(helper); ok {
		var first, second int
		if _, err := fmt.Sscanf(cpus, "%d,%d", &first, &second); err != nil {
			t.Fatal(err)
		}
		testMachineAffinity(t, first, second)
		return
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var original unix.CPUSet
	if err := unix.SchedGetaffinity(0, &original); err != nil {
		t.Fatal(err)
	}
	if original.Count() < 2 {
		t.Skip("requires two allowed CPUs")
	}
	var cpus []int
	for cpu := 0; len(cpus) < 2; cpu++ {
		if original.IsSet(cpu) {
			cpus = append(cpus, cpu)
		}
	}
	var single unix.CPUSet
	single.Set(cpus[0])
	if err := unix.SchedSetaffinity(0, &single); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.SchedSetaffinity(0, &original); err != nil {
			t.Fatal(err)
		}
	}()
	cmd := procenv.ControlCommand(nil, os.Args[0], "-test.run=^TestMachineCapacityFollowsLiveAffinityAndQuota$")
	cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d,%d", helper, cpus[0], cpus[1]))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("affinity helper: %v\n%s", err, output)
	}
}

func testMachineAffinity(t *testing.T, first, second int) {
	t.Helper()
	if runtime.NumCPU() != 1 {
		t.Fatalf("helper started with %d CPUs, want one", runtime.NumCPU())
	}
	root := writeCgroupV2(t, map[string]string{"cpu.max": "max 100000"})
	d, err := New(Config{
		Home: t.TempDir(), ContainerRoot: root, AdmissionStore: &admissionMemoryStore{},
		HeadroomFraction: -1, Budget: userconfig.Budget{IgnoreExternal: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.initLedger(); err != nil {
		t.Fatal(err)
	}
	if s := d.ledger.Snapshot(); s.TotalMilliCores != 1000 {
		t.Fatalf("initial ledger %d millicores, want 1000", s.TotalMilliCores)
	}
	check := func(want int64) {
		t.Helper()
		d.refreshHostSample(true)
		s := d.ledger.Snapshot()
		if d.machineCores != float64(want)/1000 || s.TotalMilliCores != want || s.Available.MilliCores != want {
			t.Fatalf("machine %.3f, ledger %d, available %d; want %d millicores", d.machineCores, s.TotalMilliCores, s.Available.MilliCores, want)
		}
	}
	var allowed unix.CPUSet
	allowed.Set(first)
	allowed.Set(second)
	if err := unix.SchedSetaffinity(os.Getpid(), &allowed); err != nil {
		t.Fatal(err)
	}
	check(2000)
	quota := filepath.Join(root, "sys", "fs", "cgroup", "cpu.max")
	mustWrite(t, quota, "175000 100000")
	check(1750)
	allowed.Clear(first)
	if err := unix.SchedSetaffinity(os.Getpid(), &allowed); err != nil {
		t.Fatal(err)
	}
	check(1000)
}
