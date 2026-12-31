package wingd_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func minShareConfig(t *testing.T, share, externalCores float64) wingd.Config {
	t.Helper()
	sampler := newFakeSampler(10, 64<<30)
	sampler.set(wingd.HostStat{
		TotalCores: 10, TotalMemoryBytes: 64 << 30, FreeMemoryBytes: 32 << 30,
		LoadAverage: externalCores, BusyCores: externalCores, LoadMeasured: true, CPUMeasured: true, MemoryMeasured: true,
	})
	return wingd.Config{
		Home: shortHome(t), Version: "v1", Sampler: sampler,
		AdmissionPolicy: &wingd.AdmissionPolicy{Mode: admission.ModeAuto, MinCPUShare: share},
	}
}

func TestMinCPUShareLimitsWhatExternalLoadWithholds(t *testing.T) {
	const external, minShare = "external load", "minimum CPU share"
	total := float64(64 << 30)
	reserve := uint64(0.2 * total)
	for _, tc := range []struct {
		name                      string
		share, busy               float64
		budget                    userconfig.Budget
		cpuMax                    string
		reserved, offered, shared float64
		reasons                   []string
	}{
		{name: "off", busy: 9.5, reserved: 2, offered: 0.5, reasons: []string{external}},
		{name: "share decides", share: 0.3, busy: 9.5, reserved: 2, offered: 3, shared: 3, reasons: []string{external, minShare}},
		{name: "load leaves more than the share", share: 0.3, busy: 4, reserved: 2, offered: 6, shared: 3, reasons: []string{external}},
		{name: "load within the reserve", share: 0.3, busy: 1, reserved: 2, offered: 8, shared: 3},
		{name: "reserve caps the share", share: 0.9, busy: 9.5, reserved: 2, offered: 8, shared: 8},
		{name: "budget caps the share", share: 0.5, busy: 9.5, budget: userconfig.Budget{Cores: 3}, reserved: 2, offered: 3, shared: 3},
		{name: "external load ignored", share: 0.3, busy: 9.5, budget: userconfig.Budget{IgnoreExternal: true}, reserved: 2, offered: 8, shared: 3},
		{name: "share of the container limit", share: 0.5, busy: 5.75, cpuMax: "500000 100000", reserved: 1, offered: 2.5, shared: 2.5, reasons: []string{external, minShare}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := minShareConfig(t, tc.share, tc.busy)
			cfg.Budget = tc.budget
			if tc.cpuMax != "" {
				cfg.ContainerRoot = writeContainerFixture(t, tc.cpuMax, "max")
			}
			startDaemon(t, cfg)
			mustAcquire(t, ensure(t, cfg.Home, "v1"), coreReq("holder", 0.25))
			positions, result := acquireAsync(t, ensure(t, cfg.Home, "v1"), coreReq("waiter", tc.offered))
			queued := waitQueued(t, positions, result)
			qs, err := client.Query(t.Context(), client.Options{Home: cfg.Home, Version: "v1"})
			if err != nil {
				t.Fatal(err)
			}
			if len(qs.Waiters) != 1 {
				t.Fatalf("waiters = %+v", qs.Waiters)
			}
			for _, reason := range []string{queued.BlockingReason, qs.Waiters[0].BlockingReason} {
				for _, cause := range []string{external, minShare} {
					want := false
					for _, r := range tc.reasons {
						want = want || r == cause
					}
					if strings.Contains(reason, cause) != want {
						t.Errorf("blocking reason = %q, want %q cited = %t", reason, cause, want)
					}
				}
			}
			for _, key := range []string{"cores", "memory"} {
				r := resourceRow(t, qs, key)
				switch key {
				case "cores":
					if r.Available+r.Held != tc.offered || r.Reserved != tc.reserved || r.External != tc.busy || r.MinShare != tc.shared {
						t.Errorf("cores = %+v, want %v offered, %v reserved, %v external, %v minimum share", r, tc.offered, tc.reserved, tc.busy, tc.shared)
					}
				case "memory":
					free := float64(32<<30 - reserve)
					if tc.budget.IgnoreExternal {
						free += 32 << 30
					}
					if r.Available != free || r.MinShare != 0 {
						t.Errorf("memory = %+v, want %v available whatever the CPU share is", r, free)
					}
				}
			}
		})
	}
}

func TestMinCPUShareStartsQueuedWorkUnderExternalLoad(t *testing.T) {
	cfg := minShareConfig(t, 0.3, 9.5)
	startDaemon(t, cfg)
	mustAcquire(t, ensure(t, cfg.Home, "v1"), coreReq("first", 1))
	_, second := acquireAsync(t, ensure(t, cfg.Home, "v1"), coreReq("second", 2))
	granted := waitResult(t, second, 2*time.Second)
	if granted.err != nil {
		t.Fatal(granted.err)
	}
	positions, third := acquireAsync(t, ensure(t, cfg.Home, "v1"), wingwire.AdmissionRequest{RunID: "third", Resources: wingwire.HostResources{Cores: 2}})
	waitQueued(t, positions, third)
	if err := granted.lease.Release(); err != nil {
		t.Fatal(err)
	}
	if r := waitResult(t, third, 2*time.Second); r.err != nil {
		t.Fatal(r.err)
	}
}
