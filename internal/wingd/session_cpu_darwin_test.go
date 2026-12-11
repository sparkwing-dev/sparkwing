package wingd

import (
	"bufio"
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDarwinSessionWorker(t *testing.T) {
	mode := os.Getenv("SPARKWING_TEST_SESSION_WORKER")
	if mode == "" {
		return
	}
	if mode == "new session" {
		if _, err := unix.Setsid(); err != nil {
			t.Fatal(err)
		}
	}
	input, output := os.NewFile(3, "commands"), os.NewFile(4, "observations")
	defer input.Close()
	defer output.Close()
	commands := bufio.NewScanner(input)
	if !commands.Scan() {
		return
	}
	_, _ = fmt.Fprintln(output, os.Getpid())
	if !commands.Scan() {
		return
	}
	cpu := func() float64 {
		var u unix.Rusage
		if err := unix.Getrusage(unix.RUSAGE_SELF, &u); err != nil {
			t.Fatal(err)
		}
		return float64(u.Utime.Nano()+u.Stime.Nano()) / float64(time.Second)
	}
	start := cpu()
	for cpu()-start < .15 {
	}
	_, _ = fmt.Fprintln(output, cpu()-start)
	commands.Scan()
}

func TestReapedCPUDetachedSession(t *testing.T) {
	for _, mode := range []string{"registered", "new session", "shared holder"} {
		t.Run(mode, func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			grant := func(pid int) string {
				t.Helper()
				birth, err := admissionProcessBirth(pid)
				if err != nil {
					t.Fatal(err)
				}
				input := admissionTestInput(t, "build", 1)
				input.RootPID, input.ProcessBirth, input.Request.PID = pid, birth, pid
				return "/requests/" + admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input)).ID
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			control, send, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer control.Close()
			defer send.Close()
			receive, result, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer receive.Close()
			defer result.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			stop := context.AfterFunc(ctx, func() { _ = receive.Close() })
			defer stop()

			holder := exec.Command("/bin/sleep", "30")
			if err := holder.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Process.Kill(); _ = holder.Wait() })
			owner := holder.Process.Pid
			var ticket string
			if mode != "shared holder" {
				ticket = grant(owner)
			}
			launcher := exec.Command("/bin/sh", "-c", `read go; ("$1" -test.run='^TestDarwinSessionWorker$' < /dev/null &); echo adopted >&4; read hold`, "sh", executable)
			launcher.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			launcher.Env = append(os.Environ(), "SPARKWING_TEST_SESSION_WORKER="+mode)
			launcher.ExtraFiles = []*os.File{control, result}
			input, err := launcher.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := launcher.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = input.Close(); _ = launcher.Wait() })
			leader := launcher.Process.Pid
			if mode == "shared holder" {
				owner = leader
				grant(leader)
			} else {
				birth, err := admissionProcessBirth(leader)
				if err != nil {
					t.Fatal(err)
				}
				command := map[string]any{"pid": leader, "process_birth": birth}
				admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, ticket+"/command", command))
			}
			if _, err := fmt.Fprintln(input, "go"); err != nil {
				t.Fatal(err)
			}
			var pid int
			observations := bufio.NewReader(receive)
			var event string
			if _, err := fmt.Fscanln(observations, &event); err != nil || event != "adopted" {
				t.Fatalf("worker adoption: %q, %v", event, err)
			}
			if _, err := fmt.Fprintln(send, "identify"); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fscanln(observations, &pid); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			before, ok := darwinProcessCPUSnapshot(d.holderSample())
			if !ok || before[pid].parentPID != 1 {
				t.Fatalf("orphan %d: %+v", pid, before[pid])
			}
			if _, err := fmt.Fprintln(send, "burn"); err != nil {
				t.Fatal(err)
			}
			var want float64
			if _, err := fmt.Fscanln(observations, &want); err != nil {
				t.Fatal(err)
			}
			after, ok := darwinProcessCPUSnapshot(d.holderSample())
			end := time.Now()
			if !ok || after[pid].parentPID != 1 {
				t.Fatalf("orphan %d: %+v", pid, after[pid])
			}
			left, right := map[int]processCPUReading{pid: before[pid]}, map[int]processCPUReading{pid: after[pid]}
			owned, outside := processCPUInterval(left, right, start, end, float64(runtime.NumCPU()))
			got := owned[owner] * end.Sub(start).Seconds()
			if want < .15 || outside != 0 {
				t.Fatalf("worker used %.6f seconds, %.6f cores classified external", want, outside)
			}
			if len(owned) != 0 {
				t.Fatalf("detached worker credited to leases %v", owned)
			}
			t.Logf("worker %.6f CPU seconds, lease %.6f, known external %.6f", want, got, outside)
		})
	}
}

func TestReapedCPUDetachedWorkerAfterNestedRegistration(t *testing.T) {
	start := time.Unix(100, 0)
	born := start.Add(-time.Minute)
	table := map[int]processCPUReading{
		1:  {birth: born, startTicks: 1},
		10: {birth: born, startTicks: 10, parentPID: 1},
		11: {birth: born, startTicks: 11, parentPID: 10},
		20: {birth: born, startTicks: 20, parentPID: 11},
		21: {birth: born, startTicks: 21, parentPID: 1},
	}
	for _, mode := range []string{"both registrations visible", "nested registration ended before census"} {
		t.Run(mode, func(t *testing.T) {
			census := maps.Clone(table)
			roots := []OwnedRoot{{PID: 10, Members: []int{11}, HeldSince: born}}
			if mode == "both registrations visible" {
				roots = append(roots, OwnedRoot{PID: 20, HeldSince: born})
			} else {
				delete(census, 20)
			}
			before := maps.Clone(census)
			assignProcessCPUOwners(census, census, before, roots, nil)
			after := maps.Clone(before)
			worker := after[21]
			worker.cpuSeconds = .25
			after[21] = worker
			owned, outside := processCPUInterval(before, after, start, start.Add(time.Second), 4)
			if owned[10] != 0 || owned[20] != 0 || outside != 0 {
				t.Fatalf("detached worker CPU: %v owned, %.3f known external", owned, outside)
			}
			if before[11].owner != 10 || mode == "both registrations visible" && before[20].owner != 20 {
				t.Fatal("registered roots were not represented", before)
			}
		})
	}
}

func TestFirstWindowCPURequiresAnUntracedDarwinParent(t *testing.T) {
	start := time.Now()
	birth := start.Add(-time.Hour)
	roots := []OwnedRoot{{PID: 10, Members: []int{30}, Births: map[int]string{10: "job", 30: "command"}, HeldSince: birth}}
	for _, tc := range []struct {
		name          string
		first, second bool
		want          int
	}{{"ordinary", false, false, 10}, {"traced at first read", true, false, 0}, {"traced at second read", false, true, 0}, {"traced throughout", true, true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			mark := func(rows map[int]processCPUReading, trace bool) {
				for _, pid := range []int{20, 30} {
					var kp unix.KinfoProc
					if trace {
						kp.Proc.P_flag = 0x800
					}
					row := rows[pid]
					row.parentUncertain = darwinTraced(kp)
					rows[pid] = row
				}
			}
			first := map[int]processCPUReading{
				10: {startTicks: 10, birth: birth},
				20: {parentPID: 10, startTicks: 20, birth: birth},
				21: {parentPID: 20, startTicks: 21, birth: birth},
				30: {parentPID: 10, startTicks: 30, birth: birth},
			}
			second := maps.Clone(first)
			mark(first, tc.first)
			mark(second, tc.second)
			before := maps.Clone(first)
			assignProcessCPUOwners(first, second, before, roots, func(processCPUReading, string) bool { return true })
			if before[20].owner != tc.want || before[21].owner != tc.want || !before[30].anchor || before[30].owner != 10 || before[10].reapsUncertain != (tc.want == 0) {
				t.Fatalf("owners or reaped evidence across debugger edge: %v", before)
			}
			after := maps.Clone(before)
			for _, pid := range []int{20, 21, 30} {
				p := after[pid]
				p.cpuSeconds = .25
				after[pid] = p
			}
			got, _ := processCPUInterval(before, after, start, start.Add(time.Second), 4, roots...)
			want := .25
			if tc.want != 0 {
				want = .75
			}
			if got[10] != want {
				t.Fatalf("CPU across debugger edge %.3f, want %.3f", got[10], want)
			}
		})
	}
	var reparented unix.KinfoProc
	reparented.Proc.P_oppid = 99
	if !darwinTraced(reparented) {
		t.Fatal("saved original parent allowed debugger ancestry")
	}
}
