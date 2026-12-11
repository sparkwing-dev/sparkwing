package wingd

import (
	"context"
	"io"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestCompletedCommandCountsOnceAfterLeaseRelease(t *testing.T) {
	const work = "i=0; while [ $i -lt 150000 ]; do i=$((i+1)); done"
	t.Run("leader", func(t *testing.T) {
		checkCompletedCommandCPU(t, work, false)
	})
	t.Run("reaped subprocess", func(t *testing.T) {
		checkCompletedCommandCPU(t, "/bin/sh -c '"+work+"'; exit $?", false)
	})
	t.Run("receipt after the exit interval", func(t *testing.T) {
		checkCompletedCommandCPU(t, "/bin/sh -c '"+work+"'; exit $?", true)
	})
}

func checkCompletedCommandCPU(t *testing.T, script string, sampleZombie bool) {
	t.Helper()
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.sampler = &platformSampler{}
	root := procenv.ControlCommand(nil, "sleep", "30")
	if err := root.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Process.Kill(); _ = root.Wait() })
	rootPID := root.Process.Pid
	rootBirth, err := procgroup.ProcessBirth(rootPID)
	if err != nil {
		t.Fatal(err)
	}
	input := admissionTestInput(t, "build", 1)
	input.RootPID, input.ProcessBirth, input.Request.PID = rootPID, rootBirth, rootPID
	state := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	ticket := "/requests/" + state.ID
	sample := func() (HostStat, map[int]float64) {
		stat, owned, _, err := d.sampleHostAndOwned(d.holderSample())
		if err != nil {
			t.Fatal(err)
		}
		return stat, owned
	}
	measuredSample := func() (HostStat, map[int]float64) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		for ctx.Err() == nil {
			if stat, owned := sample(); stat.CPUMeasured {
				return stat, owned
			}
		}
		t.Fatal("host CPU counter did not advance")
		return HostStat{}, nil
	}
	sample()
	child := procenv.ControlCommand(nil, "sh", "-c", "read start; "+script)
	inputPipe, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = inputPipe.Close()
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	pid := child.Process.Pid
	birth, err := procgroup.ProcessBirth(pid)
	if err != nil {
		t.Fatal(err)
	}
	command := map[string]any{"pid": pid, "process_birth": birth}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, ticket+"/command", command))
	registrationCPU := processSelfSeconds(t, pid)
	if _, err := io.WriteString(inputPipe, "go\n"); err != nil {
		t.Fatal(err)
	}
	if err := procgroup.WaitForExit(pid); err != nil {
		t.Fatal(err)
	}
	var sampledSeconds float64
	if sampleZombie {
		stat, owned := measuredSample()
		sampledSeconds = owned[rootPID] * stat.CPUWindowEnd.Sub(stat.CPUWindowStart).Seconds()
	}
	command["finished"] = true
	for range 2 {
		admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, ticket+"/command", command))
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, ticket, nil))
	later := admissionTestInput(t, "later", 1)
	later.RootPID, later.ProcessBirth, later.Request.PID = rootPID, rootBirth, rootPID
	next := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", later))
	stat, owned := measuredSample()
	interval := stat.CPUWindowEnd.Sub(stat.CPUWindowStart)
	actual := (child.ProcessState.UserTime() + child.ProcessState.SystemTime()).Seconds() - registrationCPU
	if sampleZombie && stat.deferredOwnedCores != 0 {
		t.Fatalf("late receipt credited %.6f cores to a later interval", stat.deferredOwnedCores)
	}
	got := sampledSeconds + stat.deferredOwnedCores*interval.Seconds()
	if !stat.CPUMeasured || actual < .01 || math.Abs(got-actual) > .002 || owned[rootPID] > .001 {
		t.Fatalf("supervised child consumed %.6f CPU seconds, controller credited %.6f in %s (measured=%t)", actual, got, interval, stat.CPUMeasured)
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+next.ID, nil))
	if got := d.holderSample(); len(got) != 0 {
		t.Fatalf("completed command retained after sampling: %+v", got)
	}
	t.Logf("wait4 %.6f CPU seconds, controller %.6f", actual, got)
}

func TestProcessCPUIntervals(t *testing.T) {
	start := time.Unix(100, 0)
	old := start.Add(-time.Second)
	end := start.Add(time.Second)
	t.Run("launchd own CPU", func(t *testing.T) {
		before := map[int]processCPUReading{1: {birth: old, cpuSeconds: 4}}
		after := map[int]processCPUReading{1: {birth: old, cpuSeconds: 4.25}}
		owned, outside := processCPUInterval(before, after, start, end, 4)
		if len(owned) != 0 || outside != .25 {
			t.Fatalf("launchd CPU: %v owned, %f external", owned, outside)
		}
	})
	for _, tc := range []struct {
		name           string
		prior, current processCPUReading
		owned, outside float64
	}{
		{"same owner", processCPUReading{birth: old, owner: 1, cpuSeconds: 4}, processCPUReading{birth: old, owner: 1, cpuSeconds: 5}, 1, 0},
		{"unproven process", processCPUReading{birth: old, cpuSeconds: 4}, processCPUReading{birth: old, cpuSeconds: 5}, 0, 0},
		{"registered mid-interval", processCPUReading{birth: old, cpuSeconds: 4}, processCPUReading{birth: old, owner: 1, cpuSeconds: 5}, 0, 0},
		{"recycled pid", processCPUReading{birth: old, owner: 1, cpuSeconds: 4}, processCPUReading{birth: start.Add(time.Millisecond), owner: 1, cpuSeconds: .2}, .2, 0},
		{"counter regressed", processCPUReading{birth: old, owner: 1, cpuSeconds: 4}, processCPUReading{birth: old, owner: 1, cpuSeconds: 3}, 0, 0},
		{"reparented", processCPUReading{birth: old, owner: 1, parentPID: 1}, processCPUReading{birth: old, owner: 1, parentPID: 2, cpuSeconds: 1}, 0, 0},
		{"earlier hold", processCPUReading{birth: old, owner: 1, ownerSince: old}, processCPUReading{birth: old, owner: 1, ownerSince: start, cpuSeconds: 1}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owned, outside := processCPUInterval(map[int]processCPUReading{2: tc.prior}, map[int]processCPUReading{2: tc.current}, start, end, 4)
			if owned[1] != tc.owned || outside != tc.outside {
				t.Fatalf("owned %v, outside %v", owned, outside)
			}
		})
	}
}
