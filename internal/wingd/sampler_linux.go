//go:build linux

package wingd

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"golang.org/x/sys/unix"
)

var linuxClockTicks = cpu.ClocksPerSec

func (p *procSampler) sample(pid int) (ProcUsage, bool) {
	usages := p.sampleMany([]int{pid}, nil, nil)
	usage, ok := usages[pid]
	return usage, ok
}

func (p *procSampler) sampleMany(pids []int, members map[int][]int, observation *processCPUObservation) map[int]ProcUsage {
	scanStart := time.Now()
	procs, complete, ok := linuxProcesses()
	if !ok {
		p.unmeasuredMetrics(pids, observation)
		return nil
	}
	var owned map[int]float64
	if observation == nil && len(pids) > 0 {
		roots := make([]OwnedRoot, 0, len(pids))
		for _, pid := range pids {
			roots = append(roots, OwnedRoot{PID: pid, Members: members[pid], treeOnly: true})
		}
		if online, err := cpu.Counts(true); err == nil {
			owned, _, _ = p.families.sampleLinuxProcesses(procs, complete, roots, scanStart, time.Now, float64(online))
		} else {
			p.families.forgetSamples(time.Time{})
		}
	}
	now := time.Now()

	children := map[int][]int{}
	for processID, proc := range procs {
		children[proc.parentPID] = append(children[proc.parentPID], processID)
	}

	trees := make(map[int][]int, len(pids))
	for _, pid := range pids {
		if _, ok := procs[pid]; !ok {
			p.forget(pid)
			continue
		}
		trees[pid] = collectSubtree(pid, children, members[pid]...)
	}

	usages := make(map[int]ProcUsage, len(trees))
	p.mu.Lock()
	defer p.mu.Unlock()
	for pid, tree := range trees {
		fraction, sampled := owned[pid]
		usage := ProcUsage{Fraction: fraction, HasDescendant: len(tree) > 1}
		var memory uint64
		memoryMeasured := true
		for _, member := range tree {
			proc := procs[member]
			memory += proc.memoryBytes
			memoryMeasured = memoryMeasured && proc.memoryMeasured
		}
		p.recordMetricsLocked(pid, procs[pid].startTicks, usage.Fraction, sampled, memory, memoryMeasured, now, observation)
		if sampled {
			usages[pid] = usage
		}
	}
	return usages
}

func (s *ownedProcSampler) sampleOwned(roots []OwnedRoot, arbitratedCores float64) (map[int]float64, bool) {
	if online, err := cpu.Counts(true); err == nil {
		arbitratedCores = float64(online)
	}
	return s.sampleOwnedFrom(time.Now, roots, arbitratedCores)
}

// safety: the clock must carry a monotonic reading; a wall-only one refuses every
// root and charges the whole machine.
func (s *ownedProcSampler) sampleOwnedFrom(
	clock func() time.Time,
	roots []OwnedRoot,
	arbitratedCores float64,
) (map[int]float64, bool) {
	byRoot, _, ok := s.sampleLinuxOwned(clock, roots, arbitratedCores)
	return byRoot, ok
}

func (s *ownedProcSampler) sampleWithDeferred(roots []OwnedRoot, cores float64) (map[int]float64, float64, bool) {
	if len(roots) == 0 {
		s.forgetSamples(time.Now())
		return nil, 0, true
	}
	return s.sampleLinuxOwned(time.Now, roots, cores)
}

func (s *ownedProcSampler) sampleLinuxOwned(clock func() time.Time, roots []OwnedRoot, cores float64) (map[int]float64, float64, bool) {
	scanStart := clock()
	procs, complete, ok := linuxProcesses()
	if !ok {
		return s.unreadableCensus()
	}
	return s.sampleLinuxProcesses(procs, complete, roots, scanStart, clock, cores)
}

func (s *ownedProcSampler) sampleLinuxProcesses(procs map[int]linuxProc, complete bool, roots []OwnedRoot, scanStart time.Time, clock func() time.Time, cores float64) (map[int]float64, float64, bool) {
	linuxMarkAdoptingParents(procs, roots, linuxMayAdopt)
	verified, completeAfter, ok := linuxProcesses()
	if !ok {
		return s.unreadableCensus()
	}
	now := clock()
	processes := linuxOwnedProcesses(procs, now, linuxUptime())
	family := linuxFamilyReadings(procs, verified, processes, roots, complete && completeAfter && linuxProcMountVisible(readWholeFile("/proc/self/mounts")))
	byRoot, deferred := s.creditFamilyScan(processes, family, roots, scanWindow{startedListingAt: scanStart, readAt: now}, cores)
	return byRoot, deferred, true
}

// safety: a live process contributes its own CPU. Its reaped descendants are reconciled separately.
func linuxOwnedProcesses(procs map[int]linuxProc, now time.Time, uptimeSeconds float64) map[int]ownedProcess {
	processes := make(map[int]ownedProcess, len(procs))
	for processID, proc := range procs {
		processes[processID] = ownedProcess{
			parentPID:  proc.parentPID,
			identity:   processIdentity{pid: processID, startTicks: proc.startTicks},
			cpuSeconds: proc.selfCPUSeconds,
			startedAt:  linuxProcessStart(now, uptimeSeconds, proc.startTicks),
		}
	}
	return processes
}

func linuxFamilyReadings(procs, verified map[int]linuxProc, processes map[int]ownedProcess, roots []OwnedRoot, complete bool) map[int]processCPUReading {
	before := make(map[int]processCPUReading, len(procs))
	for pid, proc := range procs {
		before[pid] = processCPUReading{
			startTicks: proc.startTicks, parentPID: proc.parentPID, birth: processes[pid].startedAt, earliestBirth: processes[pid].startedAt,
			cpuSeconds: proc.selfCPUSeconds, reapedSeconds: proc.reapedSeconds,
			parentUncertain: procs[proc.parentPID].mayAdopt,
			reapsUncertain:  proc.mayAdopt || !complete || proc.reapedSeconds != verified[pid].reapedSeconds,
		}
	}
	after := make(map[int]processCPUReading, len(verified))
	for pid, proc := range verified {
		after[pid] = processCPUReading{startTicks: proc.startTicks, parentPID: proc.parentPID}
	}
	rows := maps.Clone(before)
	assignProcessCPUOwners(before, after, rows, roots, func(row processCPUReading, token string) bool {
		return token == strconv.FormatUint(row.startTicks, 10)
	})
	for pid := range processes {
		if row, ok := rows[pid]; !ok {
			delete(processes, pid)
		} else if row.parentUncertain {
			proc := processes[pid]
			proc.parentPID = 0
			processes[pid] = proc
		}
	}
	return rows
}

// safety: namespace init can inherit an orphan from outside its own descendants.
// Check candidate parents between the two identity censuses, including parents
// whose only observable children are already in their reaped counters.
func linuxMarkAdoptingParents(procs map[int]linuxProc, roots []OwnedRoot, mayAdopt func(int) bool) {
	var anchors []int
	for _, root := range roots {
		if !root.retired && root.PID > 0 {
			anchors = append(anchors, root.PID)
			anchors = append(anchors, root.Members...)
		}
	}
	if len(anchors) == 0 {
		return
	}
	children := make(map[int][]int)
	for pid, row := range procs {
		children[row.parentPID] = append(children[row.parentPID], pid)
	}
	for _, pid := range collectSubtree(anchors[0], children, anchors[1:]...) {
		row, ok := procs[pid]
		if ok && (len(children[pid]) != 0 || row.reapedSeconds > 0) && mayAdopt(pid) {
			row.mayAdopt = true
			procs[pid] = row
		}
	}
}

func linuxMayAdopt(pid int) bool {
	return pid <= 1 || !linuxNormalNamespacePID(readWholeFile(fmt.Sprintf("/proc/%d/status", pid)), pid)
}

func linuxNormalNamespacePID(status string, pid int) bool {
	for line := range strings.SplitSeq(status, "\n") {
		if value, ok := strings.CutPrefix(line, "NSpid:"); ok {
			ids := strings.Fields(value)
			if len(ids) == 0 || ids[0] != strconv.Itoa(pid) {
				return false
			}
			for _, id := range ids {
				n, err := strconv.Atoi(id)
				if err != nil || n <= 1 {
					return false
				}
			}
			return true
		}
	}
	return false
}

type linuxProc struct {
	mayAdopt       bool
	exited         bool
	memoryBytes    uint64
	memoryMeasured bool
	parentPID      int
	startTicks     uint64
	selfCPUSeconds float64
	reapedSeconds  float64
}

func linuxProcesses() (map[int]linuxProc, bool, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false, false
	}
	complete := true
	procs := map[int]linuxProc{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		proc, err := readLinuxProcess(pid)
		if err == nil {
			procs[pid] = proc
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, unix.ESRCH) {
			complete = false
		}
	}
	return procs, complete, true
}

func linuxProcess(pid int) (linuxProc, bool) {
	proc, err := readLinuxProcess(pid)
	return proc, err == nil
}

func readLinuxProcess(pid int) (linuxProc, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return linuxProc{}, err
	}
	proc, ok := parseLinuxProcessStat(string(data))
	if !ok {
		return linuxProc{}, fmt.Errorf("invalid stat for PID %d", pid)
	}
	return proc, nil
}

func linuxProcMountVisible(mounts string) bool {
	var found bool
	for line := range strings.SplitSeq(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[1] != "/proc" || fields[2] != "proc" {
			continue
		}
		found = true
		for option := range strings.SplitSeq(fields[3], ",") {
			if mode, ok := strings.CutPrefix(option, "hidepid="); ok && mode != "0" && mode != "off" {
				return false
			}
		}
	}
	return found
}

func parseLinuxProcessStat(line string) (linuxProc, bool) {
	rparen := strings.LastIndexByte(line, ')')
	if rparen < 0 || rparen+2 >= len(line) {
		return linuxProc{}, false
	}
	fields := strings.Fields(line[rparen+2:])
	if len(fields) < 20 {
		return linuxProc{}, false
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return linuxProc{}, false
	}
	utime, err1 := strconv.ParseFloat(fields[11], 64)
	stime, err2 := strconv.ParseFloat(fields[12], 64)
	cutime, err3 := strconv.ParseFloat(fields[13], 64)
	cstime, err4 := strconv.ParseFloat(fields[14], 64)
	startTicks, err5 := strconv.ParseUint(fields[19], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
		return linuxProc{}, false
	}
	var memory uint64
	memoryMeasured := false
	if len(fields) >= 22 {
		pages, err := strconv.ParseUint(fields[21], 10, 64)
		if err == nil && pages <= ^uint64(0)/uint64(os.Getpagesize()) {
			memory, memoryMeasured = pages*uint64(os.Getpagesize()), true
		}
	}
	return linuxProc{
		exited:      fields[0] == "Z",
		memoryBytes: memory, memoryMeasured: memoryMeasured,
		parentPID:      parent,
		startTicks:     startTicks,
		selfCPUSeconds: (utime + stime) / linuxClockTicks,
		reapedSeconds:  (cutime + cstime) / linuxClockTicks,
	}, true
}

func linuxCPUAffinity() (string, int, error) {
	status := readWholeFile("/proc/self/status")
	for line := range strings.SplitSeq(status, "\n") {
		if mask, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
			mask = strings.TrimSpace(mask)
			if count, ok := parseCpuset(mask); ok {
				return mask, count, nil
			}
		}
	}
	var mask unix.CPUSet
	if err := unix.SchedGetaffinity(os.Getpid(), &mask); err != nil {
		return "", 0, fmt.Errorf("read CPU affinity: %w", err)
	}
	return "", mask.Count(), nil
}

func sampleHost() (HostStat, error) {
	mask, cores, err := linuxCPUAffinity()
	if err != nil {
		return HostStat{}, err
	}
	stat := HostStat{TotalCores: float64(cores), cpuAffinity: mask}

	var si unix.Sysinfo_t
	if err := unix.Sysinfo(&si); err != nil {
		return stat, err
	}
	unit := uint64(si.Unit)
	if unit == 0 {
		unit = 1
	}
	stat.TotalMemoryBytes = uint64(si.Totalram) * unit
	stat.FreeMemoryBytes = uint64(si.Freeram) * unit
	stat.LoadAverage = float64(si.Loads[0]) / 65536.0
	stat.LoadMeasured = true
	stat.MemoryMeasured = true

	if avail, ok := readMemAvailable(); ok {
		stat.FreeMemoryBytes = avail
	}
	return stat, nil
}

func readMemAvailable() (uint64, bool) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Text()
		if !bytes.HasPrefix([]byte(line), []byte("MemAvailable:")) {
			continue
		}
		fields := bytes.Fields([]byte(line))
		if len(fields) < 2 {
			return 0, false
		}
		kb, err := strconv.ParseUint(string(fields[1]), 10, 64)
		if err != nil {
			return 0, false
		}
		return kb * 1024, true
	}
	return 0, false
}

func linuxProcessStart(now time.Time, uptimeSeconds float64, startTicks uint64) time.Time {
	return processStartFromUptime(now, uptimeSeconds, float64(startTicks)/linuxClockTicks)
}

func linuxUptime() float64 {
	var uptime unix.Timespec
	if unix.ClockGettime(unix.CLOCK_BOOTTIME, &uptime) == nil {
		return float64(uptime.Nano()) / float64(time.Second)
	}
	if seconds, ok := parseProcUptime(readWholeFile("/proc/uptime")); ok {
		// safety: procfs truncates uptime to centiseconds. Use the earlier possible birth.
		return seconds + 0.01
	}
	return 0
}

func readCommandCPU(pid int, token string, terminal bool) (commandExit, error) {
	familyUncertain := false
	if !terminal {
		processes, complete, ok := linuxProcesses()
		familyUncertain = !ok || !complete || !linuxProcMountVisible(readWholeFile("/proc/self/mounts"))
		for _, row := range processes {
			if row.parentPID == pid {
				familyUncertain = true
				break
			}
		}
	}
	proc, ok := linuxProcess(pid)
	if !ok || terminal && !proc.exited || strconv.FormatUint(proc.startTicks, 10) != token {
		return commandExit{}, fmt.Errorf("exit CPU unavailable for PID %d", pid)
	}
	if !terminal {
		return commandExit{Seconds: proc.selfCPUSeconds, reapedSeconds: proc.reapedSeconds, familyUncertain: familyUncertain}, nil
	}
	mayAdopt := proc.reapedSeconds > 0 && linuxMayAdopt(pid)
	parents := linuxParentChain(pid, proc)
	now := time.Now()
	return commandExit{
		familyUncertain: mayAdopt || proc.reapedSeconds > 0 && len(parents) == 0,
		PID:             pid, Birth: linuxProcessStart(now, linuxUptime(), proc.startTicks), Finished: now,
		Seconds: proc.selfCPUSeconds, StartTicks: proc.startTicks,
		reapedSeconds: proc.reapedSeconds, parentChain: parents,
	}, nil
}

func linuxParentChain(pid int, proc linuxProc) []processIdentity {
	var chain []processIdentity
	seen := make(map[processIdentity]bool)
	for proc.parentPID > 0 {
		parentPID := proc.parentPID
		parent, ok := linuxProcess(parentPID)
		if !ok || parent.startTicks > proc.startTicks {
			break
		}
		current, ok := linuxProcess(pid)
		if !ok || current.startTicks != proc.startTicks || current.parentPID != parentPID {
			break
		}
		id := processIdentity{parentPID, parent.startTicks}
		if seen[id] {
			break
		}
		seen[id] = true
		chain = append(chain, id)
		pid, proc = parentPID, parent
	}
	return chain
}
