package wingd

import (
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestLinuxCommandFamilyMatchesWait4(t *testing.T) {
	if os.Args[len(os.Args)-1] == "cpu-family-wrapper" {
		runCPUFamilyWrapper(t)
		return
	}
	for _, tc := range []struct {
		name                                                                      string
		sampleMidway, sampleAfterReap, reportChild, sampleZombie, fractionalQuota bool
	}{
		{name: "between samples"},
		{name: "runtime above sustained quota", fractionalQuota: true},
		{name: "sampled child reaped by live parent", sampleMidway: true, sampleAfterReap: true},
		{name: "nested receipts", reportChild: true},
		{name: "sampled nested receipts across windows", sampleMidway: true, reportChild: true, sampleZombie: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "family", 1)))
			post := func(path string, pid int, token string, finished bool) {
				t.Helper()
				admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests/"+held.ID+"/"+path, map[string]any{"pid": pid, "process_birth": token, "finished": finished}))
			}
			root, _, _, rootBirth := startMeasuredTestProcess(t, "read x")
			post("process", root.Process.Pid, rootBirth, false)
			sampler := newOwnedCPUSampler()
			d.ownedSampler = sampler
			d.sampler = &platformSampler{}
			d.container = containerSensorFor(Config{})
			if tc.fractionalQuota {
				d.container = newContainerSensor(writeCgroupV2(t, map[string]string{"cpu.max": "250000 1000000"}))
			}
			var credited float64
			sample := func() {
				t.Helper()
				start := sampler.lastAt
				_, owned, measured, err := d.sampleHostAndOwned(d.holderSample())
				if !measured || err != nil {
					t.Fatalf("process family sample: measured %v, error %v", measured, err)
				}
				if !start.IsZero() {
					credited += owned[root.Process.Pid] * sampler.lastAt.Sub(start).Seconds()
				}
			}
			sample()
			// safety: unrelated CPU must stay out of the receipt. A distinct kernel tick
			// also makes the wrapper's quantized birth unambiguously inside the interval.
			consumeProcessCPU(t, time.Duration(2*float64(time.Second)/linuxClockTicks))
			command, input, output, birth := startCPUFamilyCommand(t, procenv.HostCommand(os.Args[0], "-test.run=^TestLinuxCommandFamilyMatchesWait4$", "--", "cpu-family-wrapper"))
			wrapper := command.Process.Pid
			stall := newProcSampler()
			var stallSeconds float64
			var initialLow, initialHigh, finalLow, finalHigh int64
			sampleStall := func(child int) {
				if !tc.sampleAfterReap {
					return
				}
				readTicks := func() int64 {
					v := readProcFamilyTicks(t, wrapper).total()
					if child > 0 {
						v += readProcFamilyTicks(t, child).total()
					}
					return v
				}
				low := readTicks()
				start := stall.families.lastAt
				usage, ok := stall.CPUUsage(wrapper)
				high := readTicks()
				if start.IsZero() {
					initialLow, initialHigh = low, high
				}
				finalLow, finalHigh = low, high
				if ok {
					stallSeconds += usage.Fraction * stall.families.lastAt.Sub(start).Seconds()
				}
			}
			read := func() string {
				t.Helper()
				line, err := output.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(line)
			}
			send := func(line string) {
				t.Helper()
				if _, err := fmt.Fprintln(input, line); err != nil {
					t.Fatal(err)
				}
			}
			if got := read(); got != "ready to register" {
				t.Fatal(got)
			}
			post("command", wrapper, birth, false)
			registrationTicks := readProcFamilyTicks(t, wrapper).total()
			send("start")
			child, err := strconv.Atoi(read())
			if err != nil {
				t.Fatal(err)
			}
			childBirth, err := procgroup.ProcessBirth(child)
			if err != nil {
				t.Fatal(err)
			}
			if tc.reportChild {
				post("command", child, childBirth, false)
				registrationTicks += readProcFamilyTicks(t, child).total()
			}
			if tc.sampleAfterReap {
				send("warm")
				if line := read(); line != "ready" {
					t.Fatalf("wrapper: %q", line)
				}
			}
			sampleStall(child)
			if tc.sampleAfterReap && initialLow < 5 {
				t.Fatalf("only %d ticks preceded the first live sample", initialLow)
			}
			send("run")
			if line := read(); line != "midway" {
				t.Fatalf("child: %q", line)
			}
			if tc.sampleMidway {
				sample()
				sampleStall(child)
			}
			send("finish")
			if line := read(); line != "finished" {
				t.Fatalf("child: %q", line)
			}
			if tc.reportChild {
				post("command", child, childBirth, true)
			}
			if tc.sampleZombie {
				sample()
			}
			send("reap")
			if line := read(); line != "reaped" {
				t.Fatalf("wrapper: %q", line)
			}
			if tc.sampleAfterReap {
				sample()
				sampleStall(0)
			}
			send("usage")
			childUser, childSystem := reapedChildCPU(t, read())
			send("exit")
			if err := procgroup.WaitForExit(wrapper); err != nil {
				t.Fatal(err)
			}
			terminal := readProcFamilyTicks(t, wrapper)
			post("command", wrapper, birth, true)
			if err := command.Wait(); err != nil {
				t.Fatal(err)
			}
			sample()
			want := (command.ProcessState.UserTime() + command.ProcessState.SystemTime()).Seconds()
			terminal.checkRusage(t, command.ProcessState, childUser, childSystem)
			if tc.sampleAfterReap {
				minTicks, maxTicks := finalLow-initialHigh, finalHigh-initialLow
				got := int64(math.Round(stallSeconds * linuxClockTicks))
				if minTicks <= 0 || got < minTicks || got > maxTicks {
					t.Fatalf("live tree measured %d ticks, kernel interval [%d, %d]", got, minTicks, maxTicks)
				}
			}
			if want < .05 || math.Abs(credited*linuxClockTicks-float64(terminal.total()-registrationTicks)) > 1e-8 {
				t.Fatalf("credited %.4f CPU seconds, kernel %d ticks, wait4 %.4f", credited, terminal.total(), want)
			}
		})
	}
}

func TestLinuxReapedCPURequiresACompleteCensus(t *testing.T) {
	start := time.Now()
	table := map[int]linuxProc{7: {startTicks: 8, reapedSeconds: 1}}
	root := []OwnedRoot{{PID: 7, HeldSince: start.Add(-time.Hour)}}
	for _, tc := range []struct {
		mounts   string
		complete bool
		rollup   float64
		want     bool
	}{
		{"proc /proc proc rw 0 0", true, 1, true},
		{"proc /proc proc rw,hidepid=0 0 0", true, 1, true},
		{"proc /proc proc rw,hidepid=invisible 0 0", true, 1, false},
		{"proc /proc proc rw,hidepid=2 0 0", true, 1, false},
		{"", true, 1, false},
		{"proc /proc proc rw 0 0", false, 1, false},
		{"proc /proc proc rw 0 0", true, 2, false},
	} {
		after := map[int]linuxProc{7: {startTicks: 8, reapedSeconds: tc.rollup}}
		rows := linuxFamilyReadings(table, after, linuxOwnedProcesses(table, start, 100), root, tc.complete && linuxProcMountVisible(tc.mounts))
		if row := rows[7]; row.reapsUncertain == tc.want || row.owner != 7 {
			t.Fatalf("mount %q, complete %v, reaped %.0f, got %+v", tc.mounts, tc.complete, tc.rollup, row)
		}
	}
}

func TestFirstWindowCPURequiresAVerifiedLinuxNamespaceParent(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		normal       bool
	}{
		{"ordinary", "Name:\tworker\nNSpid:\t10\n", true},
		{"nested ordinary", "NSpid:\t10\t42\n", true},
		{"namespace init", "NSpid:\t10\t1\n", false},
		{"unreadable", "", false},
		{"wrong process", "NSpid:\t11\n", false},
		{"malformed", "NSpid:\t10\t?\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roots := []OwnedRoot{{PID: 10, Members: []int{30}, Births: map[int]string{10: "10", 30: "30"}}}
			first := map[int]linuxProc{
				10: {startTicks: 10, reapedSeconds: .5}, 20: {parentPID: 10, startTicks: 20}, 21: {parentPID: 20, startTicks: 21},
				30: {parentPID: 10, startTicks: 30}, 40: {startTicks: 40}, 41: {parentPID: 40, startTicks: 41},
			}
			second := maps.Clone(first)
			reads := make(map[int]int)
			linuxMarkAdoptingParents(first, roots, func(pid int) bool {
				reads[pid]++
				return pid == 10 && !linuxNormalNamespacePID(tc.status, pid)
			})
			if !maps.Equal(reads, map[int]int{10: 1, 20: 1}) {
				t.Fatalf("namespace status reads: %v", reads)
			}
			procs := linuxOwnedProcesses(first, time.Now(), 100)
			family := linuxFamilyReadings(first, second, procs, roots, true)
			direct := ownedProcessOwners(roots, procs)
			owner := 0
			if tc.normal {
				owner = 10
			}
			for _, pid := range []int{20, 21} {
				if family[pid].owner != owner || direct[procs[pid].identity] != owner {
					t.Fatalf("PID %d family owner %d, direct owner %d, want %d", pid, family[pid].owner, direct[procs[pid].identity], owner)
				}
			}
			if family[30].owner != 10 || !family[30].anchor || direct[procs[30].identity] != 10 || family[10].reapsUncertain == tc.normal {
				t.Fatalf("registered member or reaped counter: %v", family)
			}
		})
	}
}
