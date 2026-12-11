//go:build linux || darwin

package wingd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/process"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func processSelfSeconds(t *testing.T, pid int) float64 {
	t.Helper()
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		t.Fatal(err)
	}
	counters, err := p.Times()
	if err != nil {
		t.Fatal(err)
	}
	return counters.User + counters.System
}

func startCPUFamilyCommand(t *testing.T, cmd *exec.Cmd) (*exec.Cmd, io.Writer, *bufio.Reader, string) {
	t.Helper()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	birth, err := procgroup.ProcessBirth(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return cmd, stdin, bufio.NewReader(stdout), birth
}

func runCPUFamilyWrapper(t *testing.T) {
	t.Helper()
	scanner := bufio.NewScanner(os.Stdin)
	fmt.Println("ready to register")
	if !scanner.Scan() || scanner.Text() != "start" {
		return
	}
	child := procenv.HostCommand("/bin/sh", "-c", `burn() { i=0; while [ "$i" -lt 120000 ]; do i=$((i+1)); done; }; read x; burn; echo midway; read x; burn`)
	child.Stdout = os.Stdout
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	fmt.Println(child.Process.Pid)
	for scanner.Scan() {
		switch scanner.Text() {
		case "warm":
			consumeProcessCPU(t, 75*time.Millisecond)
			fmt.Println("ready")
		case "run", "finish":
			if _, err := io.WriteString(input, "run\n"); err != nil {
				t.Fatal(err)
			}
			if scanner.Text() == "finish" {
				if err := procgroup.WaitForExit(child.Process.Pid); err != nil {
					t.Fatal(err)
				}
				fmt.Println("finished")
			}
		case "reap":
			if err := child.Wait(); err != nil {
				t.Fatal(err)
			}
			fmt.Println("reaped")
		case "usage":
			if runtime.GOOS == "linux" {
				var reaped syscall.Rusage
				if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &reaped); err != nil {
					t.Fatal(err)
				}
				fmt.Println(reaped.Utime.Nano(), reaped.Stime.Nano())
			} else {
				fmt.Println(child.ProcessState.UserTime().Nanoseconds(), child.ProcessState.SystemTime().Nanoseconds())
			}
		case "exit":
			return
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}

type procFamilyTicks [4]int64

func readProcFamilyTicks(t *testing.T, pid int) procFamilyTicks {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	var ticks procFamilyTicks
	for i := range ticks {
		ticks[i], err = strconv.ParseInt(fields[11+i], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
	}
	return ticks
}

func (ticks procFamilyTicks) total() int64 { return ticks[0] + ticks[1] + ticks[2] + ticks[3] }

func reapedChildCPU(t *testing.T, reply string) (user, system time.Duration) {
	t.Helper()
	var u, s int64
	if _, err := fmt.Sscan(reply, &u, &s); err != nil {
		t.Fatal(err)
	}
	return time.Duration(u), time.Duration(s)
}

func (ticks procFamilyTicks) checkRusage(t *testing.T, state *os.ProcessState, childUser, childSystem time.Duration) {
	t.Helper()
	actual := []time.Duration{state.UserTime() - childUser, state.SystemTime() - childSystem, childUser, childSystem}
	for i, v := range actual {
		// safety: procfs truncates to USER_HZ. The wrapper's RUSAGE_CHILDREN observes its cumulative reaped counters.
		difference := v.Seconds() - float64(ticks[i])/cpu.ClocksPerSec
		if difference < -2e-6 || difference > 1/cpu.ClocksPerSec+2e-6 {
			t.Fatalf("CPU field %d: procfs %d ticks at %.0f Hz, wait4 %s", i, ticks[i], cpu.ClocksPerSec, v)
		}
	}
}

func TestReapedCPUNestedLeases(t *testing.T) {
	if os.Args[len(os.Args)-1] == "cpu-family-wrapper" {
		runCPUFamilyWrapper(t)
		return
	}
	for _, mode := range []string{"one lease", "pre-existing child", "foreign child exits without receipt", "foreign lease released", "both receipts"} {
		t.Run(mode, func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			d.sampler = &platformSampler{}
			ownedSampler := newOwnedCPUSampler()
			d.ownedSampler = ownedSampler
			grant := func(name string) (int, string) {
				t.Helper()
				proc, _, _, birth := startCPUFamilyCommand(t, procenv.ControlCommand(nil, "/bin/sh", "-c", "read hold"))
				pid := proc.Process.Pid
				input := admissionTestInput(t, name, 1)
				input.RootPID, input.ProcessBirth, input.Request.PID = pid, birth, pid
				held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
				return pid, "/requests/" + held.ID
			}
			a, first := grant("parent")
			b, second := 0, ""
			if mode != "one lease" && mode != "pre-existing child" {
				b, second = grant("child")
			}
			var parent, worker, shared float64
			var partial map[int]bool
			sample := func() {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				for ctx.Err() == nil {
					start := ownedSampler.lastAt
					roots := d.holderSample()
					stat, owned, measured, err := d.sampleHostAndOwned(roots)
					if err != nil {
						t.Fatal(err)
					}
					if !measured {
						continue
					}
					window := stat.CPUWindowEnd.Sub(stat.CPUWindowStart).Seconds()
					if runtime.GOOS == "linux" {
						if start.IsZero() {
							continue
						}
						window = ownedSampler.lastAt.Sub(start).Seconds()
					}
					parent += owned[a] * window
					worker += owned[b] * window
					shared += stat.deferredOwnedCores * window
					if stat.deferredOwnedCores > 0 {
						partial = make(map[int]bool)
						for _, root := range roots {
							partial[root.PID] = root.scope != nil && root.scope.partial
						}
					}
					return
				}
				t.Fatal("no measured CPU interval")
			}
			sample()
			consumeProcessCPU(t, 25*time.Millisecond)
			cmd, input, output, birth := startCPUFamilyCommand(t, procenv.HostCommand(os.Args[0], "-test.run=^TestReapedCPUNestedLeases$", "--", "cpu-family-wrapper"))
			read := func() string {
				t.Helper()
				line, err := output.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(line)
			}
			send := func(command string) {
				t.Helper()
				if _, err := fmt.Fprintln(input, command); err != nil {
					t.Fatal(err)
				}
			}
			expect := func(command, reply string) {
				t.Helper()
				send(command)
				if got := read(); got != reply {
					t.Fatalf("%s: %q, want %q", command, got, reply)
				}
			}
			register := func(ticket string, pid int, token string, finished bool) {
				t.Helper()
				admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, ticket+"/command", map[string]any{"pid": pid, "process_birth": token, "finished": finished}))
			}
			if got := read(); got != "ready to register" {
				t.Fatal(got)
			}
			var wrapperAtRegistration float64
			registerWrapper := func() {
				register(first, cmd.Process.Pid, birth, false)
				wrapperAtRegistration = processSelfSeconds(t, cmd.Process.Pid)
			}
			if mode != "pre-existing child" {
				registerWrapper()
			}
			send("start")
			child, err := strconv.Atoi(read())
			if err != nil {
				t.Fatal(err)
			}
			childBirth, err := procgroup.ProcessBirth(child)
			if err != nil {
				t.Fatal(err)
			}
			var childAtRegistration float64
			if second != "" {
				register(second, child, childBirth, false)
				childAtRegistration = processSelfSeconds(t, child)
			}
			expect("run", "midway")
			if mode == "pre-existing child" {
				registerWrapper()
			}
			expect("finish", "finished")
			var childTerminal procFamilyTicks
			if mode == "both receipts" {
				if runtime.GOOS == "linux" {
					childTerminal = readProcFamilyTicks(t, child)
				}
				register(second, child, childBirth, true)
			}
			if mode == "foreign lease released" {
				admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, second, nil))
			}
			expect("reap", "reaped")
			send("usage")
			childUser, childSystem := reapedChildCPU(t, read())
			childCPU := (childUser + childSystem).Seconds()
			if mode == "foreign child exits without receipt" || mode == "both receipts" {
				sample()
			}
			send("exit")
			if err := procgroup.WaitForExit(cmd.Process.Pid); err != nil {
				t.Fatal(err)
			}
			var terminal procFamilyTicks
			if runtime.GOOS == "linux" {
				terminal = readProcFamilyTicks(t, cmd.Process.Pid)
			}
			register(first, cmd.Process.Pid, birth, true)
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			sample()
			actual := (cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()).Seconds()
			tol, wantTotal, reaped := .004, actual, childCPU
			direct := childCPU
			if runtime.GOOS == "linux" {
				terminal.checkRusage(t, cmd.ProcessState, childUser, childSystem)
				wantTotal = float64(terminal.total()) / cpu.ClocksPerSec
				reaped = float64(terminal[2]+terminal[3]) / cpu.ClocksPerSec
				direct = float64(childTerminal[0]+childTerminal[1]) / cpu.ClocksPerSec
				tol = 1e-8
			}
			wantTotal -= wrapperAtRegistration
			wantChild, wantShared := 0.0, 0.0
			switch mode {
			case "pre-existing child":
				wantTotal -= reaped
			case "both receipts":
				// safety: Linux exposes the child's exit and its parent's rollup in
				// independently rounded ticks. Each can prove CPU the other missed.
				wantChild = direct - childAtRegistration
				wantShared = max(0, reaped-direct)
				wantTotal += max(0, direct-reaped) - childAtRegistration
			case "foreign child exits without receipt", "foreign lease released":
				wantShared = reaped
			}
			if childCPU < .05 || math.Abs(parent+worker+shared-wantTotal) > tol {
				t.Fatalf("wait4 %.6f CPU seconds, total %.6f, want %.6f", actual, parent+worker+shared, wantTotal)
			}
			if math.Abs(worker-wantChild) > tol || math.Abs(shared-wantShared) > tol {
				t.Fatalf("child %.6f, want %.6f; aggregate only %.6f, want %.6f; exit %.6f, reaped %.6f", worker, wantChild, shared, wantShared, direct, reaped)
			}
			if wantShared > 0 && (!partial[a] || mode != "foreign lease released" && !partial[b]) {
				t.Fatal("ambiguous rollup reported as a complete lease measurement", partial)
			}
			t.Logf("wait4 %.6f CPU seconds, parent %.6f, child %.6f, aggregate only %.6f", actual, parent, worker, shared)
		})
	}
}
