package wingd_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func liveCPUStat(load float64) wingd.HostStat {
	return wingd.HostStat{
		TotalCores:       8,
		TotalMemoryBytes: 16 << 30,
		FreeMemoryBytes:  16 << 30,
		LoadAverage:      load,

		BusyCores:      load,
		LoadMeasured:   true,
		CPUMeasured:    true,
		MemoryMeasured: true,
	}
}

func TestHeadroomSamplerLoopAdmitsAfterExternalCPUDrops(t *testing.T) {
	home := shortHome(t)
	sampler := newFakeSampler(8, 16<<30)
	sampler.set(liveCPUStat(4.2))
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          sampler,
		HeadroomFraction: -1,
		SampleInterval:   10 * time.Millisecond,
		HeadroomMaxAge:   120 * time.Millisecond,
		CapacityInterval: time.Hour,
		StallWindow:      time.Hour,
		StallInterval:    time.Hour,
	})

	holderClient := ensure(t, home, "")
	mustAcquire(t, holderClient, coreReq("cpu-holder", 0.1))
	cl := ensure(t, home, "")
	positions, result := acquireAsync(t, cl, wingwire.AdmissionRequest{
		RunID:    "cpu-recovery",
		SubLease: true,
		Resources: wingwire.HostResources{
			Cores: 3.8,
		},
	})
	if q := waitQueued(t, positions, result); !strings.Contains(q.BlockingReason, "external load") {
		t.Fatalf("initial blocking reason = %q, want external CPU pressure", q.BlockingReason)
	}

	sampler.set(liveCPUStat(4.0))
	r := waitResult(t, result, 2*time.Second)
	if r.err != nil || r.lease == nil || r.lease.RunID != "cpu-recovery" {
		t.Fatalf("run after CPU recovery = lease=%v err=%v", r.lease, r.err)
	}
}

func TestHeadroomRefreshUpdatesTheReasonInTheQueueView(t *testing.T) {
	home := shortHome(t)
	sampler := newFakeSampler(8, 16<<30)
	sampler.set(liveCPUStat(4.2))
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          sampler,
		HeadroomFraction: -1,
		SampleInterval:   10 * time.Millisecond,
		HeadroomMaxAge:   120 * time.Millisecond,
		CapacityInterval: time.Hour,
		StallWindow:      time.Hour,
		StallInterval:    time.Hour,
	})

	holderClient := ensure(t, home, "")
	mustAcquire(t, holderClient, coreReq("reason-holder", 0.1))
	cl := ensure(t, home, "")
	positions, result := acquireAsync(t, cl, wingwire.AdmissionRequest{
		RunID:    "reason-refresh",
		SubLease: true,
		Resources: wingwire.HostResources{
			Cores: 5,
		},
	})
	initial := waitQueued(t, positions, result)
	if initial.BlockingReason == "" {
		t.Fatal("initial queued update has no blocking reason")
	}

	sampler.set(liveCPUStat(3.8))
	refreshed := waitQueueView(t, home, "reason-refresh", func(w wingwire.Waiter) bool {
		return w.BlockingReason != "" && !strings.Contains(w.BlockingReason, "external load 4.2")
	})
	if refreshed.Position != initial.Position || !strings.Contains(refreshed.BlockingReason, "available") || !strings.Contains(refreshed.BlockingReason, "external load") {
		t.Fatalf("refreshed waiter = %+v, was %+v", refreshed, initial)
	}
	select {
	case r := <-result:
		t.Fatalf("run resolved despite needing 5 cores: lease=%v err=%v", r.lease, r.err)
	default:
	}
}
