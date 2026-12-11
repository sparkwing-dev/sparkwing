//go:build darwin || linux

package wingd

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
)

func TestFirstWindowCPURequiresEnrollmentBeforeFork(t *testing.T) {
	for _, enrollFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("enroll_before_fork_%t", enrollFirst), func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			d.sampler = &platformSampler{}
			sampler := newOwnedCPUSampler()
			d.ownedSampler = sampler
			grant := func(name string) (string, int, string) {
				t.Helper()
				cmd, _, _, token := startCPUFamilyCommand(t, procenv.ControlCommand(nil, "/bin/sh", "-c", "read stop"))
				pid := cmd.Process.Pid
				input := admissionTestInput(t, name, .25)
				input.RootPID, input.Request.PID, input.ProcessBirth = pid, pid, token
				st := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
				if st.State != "granted" {
					t.Fatal(st)
				}
				return "/requests/" + st.ID + "/command", pid, token
			}
			job, _, _ := grant("compiler")
			neighbor, otherPID, otherBirth := grant("neighbor")
			baselineReady := false
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
				st, _, ok, err := d.sampleHostAndOwned(d.holderSample())
				if err != nil {
					t.Fatal(err)
				}
				if ok && st.CPUMeasured {
					baselineReady = true
					break
				}
			}
			if !baselineReady {
				t.Fatal("host and process counters did not establish a baseline")
			}

			register := func(path string, pid int, token string) {
				t.Helper()
				admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, path, map[string]any{"pid": pid, "process_birth": token}))
			}
			shell, in, out, shellBirth := startCPUFamilyCommand(t, procenv.HostCommand(os.Args[0], "-test.run=^TestReapedCPUNestedLeases$", "--", "cpu-family-wrapper"))
			send := func(line string) {
				t.Helper()
				if _, err := fmt.Fprintln(in, line); err != nil {
					t.Fatal(err)
				}
			}
			read := func() string {
				t.Helper()
				line, err := out.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(line)
			}
			if line := read(); line != "ready to register" {
				t.Fatal(line)
			}
			if enrollFirst {
				register(job, shell.Process.Pid, shellBirth)
				consumeProcessCPU(t, 25*time.Millisecond)
			}
			send("start")
			child, err := strconv.Atoi(read())
			if err != nil {
				t.Fatal(err)
			}
			send("run")
			if line := read(); line != "midway" {
				t.Fatal(line)
			}
			if !enrollFirst {
				register(job, shell.Process.Pid, shellBirth)
			}
			register(neighbor, otherPID, otherBirth)
			actual := processSelfSeconds(t, child)
			if actual < .05 {
				t.Fatalf("worker consumed only %.6fs", actual)
			}
			var stat HostStat
			var byRoot map[int]float64
			var ok bool
			previous := sampler.lastAt
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
				stat, byRoot, ok, err = d.sampleHostAndOwned(d.holderSample())
				if err != nil {
					t.Fatal(err)
				}
				if !stat.cpuWindowUnchanged {
					break
				}
			}
			if !ok {
				t.Fatalf("first CPU window unavailable: measured=%v, unchanged=%v, start=%v, end=%v", stat.CPUMeasured, stat.cpuWindowUnchanged, stat.CPUWindowStart, stat.CPUWindowEnd)
			}

			elapsed := stat.CPUWindowEnd.Sub(stat.CPUWindowStart)
			if runtime.GOOS == "linux" {
				elapsed = sampler.lastAt.Sub(previous)
			}
			got := stat.deferredOwnedCores * elapsed.Seconds()
			total := got
			for _, cores := range byRoot {
				total += cores * elapsed.Seconds()
			}
			if enrollFirst && (math.Abs(got-actual) > .025 || math.Abs(total-actual) > .025) || !enrollFirst && total > .025 {
				t.Fatalf("worker %.6fs, machine-only %.6fs, total %.6fs, interval %s", actual, got, total, elapsed)
			}
			send("finish")
			if line := read(); line != "finished" {
				t.Fatal(line)
			}
			send("reap")
			if line := read(); line != "reaped" {
				t.Fatal(line)
			}
			send("exit")
			if err := shell.Wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
