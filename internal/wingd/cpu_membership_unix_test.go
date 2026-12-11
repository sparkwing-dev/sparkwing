//go:build linux || darwin

package wingd

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestCommandCPUStartsAtRegistration(t *testing.T) {
	if os.Args[len(os.Args)-1] == "cpu-before-registration" {
		for in := bufio.NewScanner(os.Stdin); in.Scan(); {
			if in.Text() == "exit" {
				return
			}
			fmt.Println(consumeProcessCPU(t, 120*time.Millisecond).Nanoseconds())
		}
		return
	}
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprintf("sample_live_%t", live), func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			d.sampler = &platformSampler{}
			sampler := newOwnedCPUSampler()
			d.ownedSampler = sampler
			root, _, _, birth := startCPUFamilyCommand(t, procenv.HostCommand("/bin/sh", "-c", "read stop"))
			pid := root.Process.Pid
			input := admissionTestInput(t, "build", 1)
			input.Request.PID, input.RootPID, input.ProcessBirth = pid, pid, birth
			ticket := "/requests/" + admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input)).ID
			_, _, _, err := d.sampleHostAndOwned(d.holderSample())
			if err != nil {
				t.Fatal(err)
			}
			cmd, in, out, token := startCPUFamilyCommand(t, procenv.HostCommand(os.Args[0], "-test.run=^TestCommandCPUStartsAtRegistration$", "--", "cpu-before-registration"))
			burn := func() float64 {
				t.Helper()
				if _, err := fmt.Fprintln(in, "run"); err != nil {
					t.Fatal(err)
				}
				var ns int64
				if _, err := fmt.Fscan(out, &ns); err != nil {
					t.Fatal(err)
				}
				return time.Duration(ns).Seconds()
			}
			before := burn()
			if before < .12 {
				t.Fatalf("pre-registration work consumed %.6f CPU seconds", before)
			}
			register := func(done bool) {
				admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, ticket+"/command", map[string]any{"pid": cmd.Process.Pid, "process_birth": token, "finished": done}))
			}
			register(false)
			want := burn()
			sample := func() float64 {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				for ctx.Err() == nil {
					begin := sampler.lastAt
					roots := d.holderSample()
					st, byRoot, ok, err := d.sampleHostAndOwned(roots)
					if err != nil {
						t.Fatal(err)
					}
					if st.cpuWindowUnchanged {
						continue
					}
					if !ok {
						t.Fatal("no measured CPU interval")
					}
					duration := st.CPUWindowEnd.Sub(st.CPUWindowStart)
					if runtime.GOOS == "linux" {
						duration = sampler.lastAt.Sub(begin)
					}
					d.mu.Lock()
					owned, _, _, _ := d.ownedBusyLocked(roots, byRoot)
					d.mu.Unlock()
					return duration.Seconds() * (owned + st.deferredOwnedCores)
				}
				t.Fatal("host CPU counters did not advance")
				return 0
			}
			var got float64
			if live {
				got = sample()
			}
			fmt.Fprintln(in, "exit")
			if err := procgroup.WaitForExit(cmd.Process.Pid); err != nil {
				t.Fatal(err)
			}
			register(true)
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, ticket, nil))
			got += sample()
			if math.Abs(got-want) > .025 {
				t.Fatalf("pre-registration CPU %.6fs, post-registration CPU %.6fs, credited %.6fs", before, want, got)
			}
		})
	}
}
