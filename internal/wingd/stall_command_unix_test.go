//go:build linux || darwin

package wingd

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestStallFollowsRegisteredJobCPU(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.sampler = &platformSampler{}
	d.cfg.SampleInterval, d.cfg.StallInterval, d.cfg.StallWindow = time.Second, time.Second, 80*time.Millisecond
	root, _, _, rootBirth := startCPUFamilyCommand(t, procenv.ControlCommand(nil, "/bin/sh", "-c", "read x"))
	cmd, input, output, birth := startCPUFamilyCommand(t, procenv.ControlCommand(nil, "/bin/sh", "-c", `while read x; do i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done; echo done; done`))
	request := admissionTestInput(t, "active", 2)
	request.RootPID, request.Request.PID, request.ProcessBirth = root.Process.Pid, root.Process.Pid, rootBirth
	held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", request))
	register := func(pid int, token string) {
		t.Helper()
		admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests/"+held.ID+"/command", map[string]any{"pid": pid, "process_birth": token}))
	}
	register(cmd.Process.Pid, birth)
	wait := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "waiting", 2)))
	if wait.State != "queued" {
		t.Fatalf("waiter state %q", wait.State)
	}
	poll := func() wingwire.Holder {
		d.refreshHostSample(false)
		d.stallTick()
		return queueState(t, d).Holders[0]
	}
	poll()
	worker, err := process.NewProcess(int32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	kernelCPU := func() float64 {
		t.Helper()
		usage, err := worker.Times()
		if err != nil {
			t.Fatal(err)
		}
		return usage.User + usage.System
	}
	before := kernelCPU()
	measuredBusy := false
	minimum := (descendantStallWindowMultiplier * d.cfg.stallWindow()).Seconds() + 0.05
	for i := 0; i < 20 && (i < 3 || !measuredBusy || kernelCPU()-before < minimum); i++ {
		if _, err := io.WriteString(input, "run\n"); err != nil {
			t.Fatal(err)
		}
		if line, err := output.ReadString('\n'); line != "done\n" || err != nil {
			t.Fatalf("work signal %q: %v", line, err)
		}
		h := poll()
		if h.Stalled || h.Recovery != "" {
			t.Fatalf("working registered command received recovery: %+v", h)
		}
		if h.Usage != nil && h.Usage.CPUMeasured {
			if h.Usage.CurrentCPUCores <= d.cfg.stallCPUFraction() {
				t.Fatalf("busy sample reported %+v", h.Usage)
			}
			measuredBusy = true
		}
	}
	if !measuredBusy || kernelCPU()-before < minimum {
		t.Fatal("kernel did not observe the commanded work")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var idle wingwire.Holder
	var first, last time.Time
	window := descendantStallWindowMultiplier * d.cfg.stallWindow()
	for ctx.Err() == nil {
		consumeProcessCPU(t, 40*time.Millisecond)
		idle = poll()
		metric := d.procSampler.(*procSampler).measurement.metrics[root.Process.Pid].cpu
		if !metric.measured || metric.current >= d.cfg.stallCPUFraction() {
			first, last = time.Time{}, time.Time{}
		} else {
			if first.IsZero() || metric.at.Sub(last) > d.stallSampleMaxAge() {
				first = metric.at
			}
			last = metric.at
		}
		if idle.Stalled || last.Sub(first) >= window {
			break
		}
	}
	if first.IsZero() || last.Sub(first) < window || !idle.Stalled || idle.Recovery == "" || idle.Usage == nil || !idle.Usage.CPUMeasured || idle.Usage.CurrentCPUCores >= d.cfg.stallCPUFraction() {
		t.Fatalf("idle observations spanned %v, need %v: %+v", last.Sub(first), window, idle)
	}
	second, _, _, secondBirth := startCPUFamilyCommand(t, procenv.ControlCommand(nil, "/bin/sh", "-c", "read x"))
	register(second.Process.Pid, secondBirth)
	if h := queueState(t, d).Holders[0]; h.Stalled || h.Recovery != "" {
		t.Fatalf("new command inherited idle evidence: %+v", h)
	}
}
