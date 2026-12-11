//go:build darwin

package wingd

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
)

func (p *procSampler) sample(pid int) (ProcUsage, bool) {
	usages := p.sampleMany([]int{pid}, nil, nil)
	usage, ok := usages[pid]
	return usage, ok
}

// hack: kinfo_proc's own P_pctcpu field is unmaintained on current macOS
// releases -- it reads zero even for a pegged process -- so the CPU
// percentages come from ps while the sysctl supplies only the tree shape.
func (p *procSampler) sampleMany(pids []int, members map[int][]int, observation *processCPUObservation) map[int]ProcUsage {
	procs, ok := darwinProcesses()
	if !ok {
		p.unmeasuredMetrics(pids, observation)
		return nil
	}
	children := map[int][]int{}
	byPID := map[int]unix.KinfoProc{}
	for _, kp := range procs {
		processID := int(kp.Proc.P_pid)
		byPID[processID] = kp
		children[int(kp.Eproc.Ppid)] = append(children[int(kp.Eproc.Ppid)], processID)
	}

	trees := make(map[int][]int, len(pids))
	seen := map[int]struct{}{}
	allPIDs := make([]int, 0, len(pids))
	for _, pid := range pids {
		if _, ok := byPID[pid]; !ok {
			continue
		}
		var live []int
		for _, member := range members[pid] {
			// safety: ps fails the whole sample when any listed PID is gone.
			if _, ok := byPID[member]; ok {
				live = append(live, member)
			}
		}
		tree := collectSubtree(pid, children, live...)
		trees[pid] = tree
		for _, treePID := range tree {
			if _, ok := seen[treePID]; ok {
				continue
			}
			seen[treePID] = struct{}{}
			allPIDs = append(allPIDs, treePID)
		}
	}
	cpu, memoryByPID, ok := darwinProcessResources(allPIDs)
	if !ok {
		p.unmeasuredMetrics(pids, observation)
		return nil
	}

	usages := make(map[int]ProcUsage, len(trees))
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for pid, tree := range trees {
		usage := ProcUsage{HasDescendant: len(tree) > 1}
		var sampled bool
		var memory uint64
		memoryMeasured := true
		for _, treePID := range tree {
			resident, measured := memoryByPID[treePID]
			memory += resident
			memoryMeasured = memoryMeasured && measured
			fraction, ok := cpu[treePID]
			if !ok {
				continue
			}
			usage.Fraction += fraction
			sampled = true
		}
		birth := byPID[pid].Proc.P_starttime
		p.recordMetricsLocked(pid, uint64(birth.Sec)*1_000_000+uint64(birth.Usec), usage.Fraction, sampled, memory, memoryMeasured, now, observation)
		if sampled {
			usages[pid] = usage
		}
	}
	return usages
}

func (s *ownedProcSampler) sampleOwned([]OwnedRoot, float64) (map[int]float64, bool) {
	// safety: darwin attributes owned CPU from the paired host sampler's single
	// process table. This path serves a host sampler that cannot pair, and has
	// no second way to measure.
	return nil, false
}

// safety: the paired path is reached through a type assertion, so a signature
// that drifts from the interface fails no build -- it silently stops matching
// and darwin loses the single snapshot host busy and owned must share.
var _ pairedHostOwnedSampler = (*platformSampler)(nil)

func (p *platformSampler) SampleWithOwned(roots []OwnedRoot, arbitratedCores float64) (HostStat, map[int]float64, bool, error) {
	stat, err := sampleHost()
	if err != nil {
		p.cpu = cpuTracker{}
		return stat, nil, false, err
	}
	for _, root := range roots {
		p.cpu.exits = append(p.cpu.exits, root.finished...)
	}
	current, ok := darwinProcessCPUSnapshot(roots)
	now := time.Now()
	stat.BusyCores, stat.CPUMeasured = p.cpu.busyCores(stat.TotalCores)
	before, start := p.cpu.processes, p.cpu.readAt
	stat.CPUWindowStart, stat.CPUWindowEnd = start, now
	stat.HasExternalBreakdown = true
	if p.cpu.unchanged && !start.IsZero() {
		stat.cpuWindowUnchanged = true
		stat.CPUWindowEnd = start
		return stat, nil, false, nil
	}
	sample := ownershipOf(roots)
	sample.begin(&p.cpu.membership)
	p.cpu.processes, p.cpu.readAt = current, now
	exits := p.cpu.exits
	p.cpu.exits = nil
	if !ok || !stat.CPUMeasured || len(before) == 0 {
		return stat, nil, false, nil
	}
	completed, workloadOnly := reapedCPUInterval(before, current, exits, start, now, arbitratedCores, roots)
	live := current
	for _, exit := range exits {
		if !exit.Finished.After(start) || exit.Finished.After(now) {
			continue
		}
		if row, seen := current[exit.PID]; seen && row.birth.Equal(exit.Birth) {
			if len(live) == len(current) {
				live = maps.Clone(current)
			}
			delete(live, exit.PID)
		}
		prior := before[exit.PID]
		sameProcess := prior.birth.Equal(exit.Birth)
		if sameProcess && (prior.owner != exit.Owner || !prior.ownerSince.Equal(exit.HeldSince)) && !exit.registered.inside(start) {
			continue
		}
		delta, valid := exit.intervalCPU(start, prior.cpuSeconds, sameProcess)
		if valid {
			cores := delta / now.Sub(start).Seconds()
			sample.receipt(cores)
			completed[processLease{exit.Owner, exit.HeldSince.UTC()}] += cores
		}
	}
	sample.measureContinuing(before, live, exits, start, now, arbitratedCores)
	owned, outside := processCPUInterval(before, live, start, now, arbitratedCores, roots...)
	workloadOnly += sample.unassignedCores(owned)
	for _, root := range roots {
		key := processLease{root.PID, root.HeldSince.UTC()}
		if cores, ok := completed[key]; ok {
			owned[root.PID] += cores
			delete(completed, key)
		}
	}
	stat.deferredOwnedCores = workloadOnly
	for _, cores := range completed {
		stat.deferredOwnedCores += cores
	}
	stat.KnownExternalCores = outside
	return stat, owned, true, nil
}

func processCPUInterval(before, after map[int]processCPUReading, start, end time.Time, cores float64, roots ...OwnedRoot) (map[int]float64, float64) {
	seconds := end.Sub(start).Seconds()
	if seconds <= 0 || cores <= 0 {
		return nil, 0
	}
	owned := make(map[int]float64)
	rootByPID := make(map[int]OwnedRoot, len(roots))
	for _, root := range roots {
		rootByPID[root.PID] = root
	}
	var external float64
	for pid, current := range after {
		prior, seen := before[pid]
		root := rootByPID[current.owner]
		registered := root.registered[pid]
		used := current.cpuSeconds
		switch {
		case seen && prior.birth == current.birth:
			sameParent := prior.parentPID == current.parentPID && prior.parentStartTicks == current.parentStartTicks
			if !sameParent && !(prior.anchor && current.anchor) || (prior.owner != current.owner || prior.ownerSince != current.ownerSince) && !registered.inside(start) {
				continue
			}
			used -= prior.cpuSeconds
		case current.birth.After(end) || (current.birth.Before(start) || current.birth.Before(current.ownerSince)) && !registered.inside(start):
			continue
		}
		used = registered.selfDelta(current.cpuSeconds, used)
		if used < 0 || used > seconds*cores || current.owner < 0 {
			continue
		}
		if current.owner > 0 {
			if root.coversCPU(pid, current.birth, start) {
				rate := used / seconds
				owned[current.owner] += rate
				root.ownership.assignLive(pid, current.owner, rate)
			}
		} else if pid == 1 {
			// safety: launchd adopts orphans, so current parentage cannot prove a worker ran outside the jobs.
			external += used / seconds
		}
	}
	return owned, external
}

func darwinProcessCPUSnapshot(roots []OwnedRoot) (map[int]processCPUReading, bool) {
	before, ok := darwinProcessBirths()
	if !ok {
		return nil, false
	}
	clock, err := loadDarwinCPUClock()
	if err != nil {
		return nil, false
	}
	sampledAt := time.Now()
	absoluteNow := clock.now()
	rows := make(map[int]processCPUReading, len(before))
	for pid, row := range before {
		if info, ok := clock.processUsage(pid); ok {
			if info.Start != 0 && info.Start <= absoluteNow {
				row.earliestBirth = datedOrUndatable(sampledAt, time.Duration(float64(absoluteNow-info.Start)*clock.nanosPerTick)+time.Nanosecond)
			}
			row.cpuSeconds = clock.seconds(info.User, info.System)
			row.reapedSeconds = clock.seconds(info.ChildUser, info.ChildSystem)
			rows[pid] = row
		}
	}
	after, ok := darwinProcessBirths()
	if !ok {
		return nil, false
	}
	assignProcessCPUOwners(before, after, rows, roots, func(row processCPUReading, token string) bool {
		return token == fmt.Sprintf("%d:%d", row.birth.Unix(), row.birth.Nanosecond()/1000)
	})
	return rows, len(rows) > 0
}

func darwinProcessBirths() (map[int]processCPUReading, bool) {
	procs, ok := darwinProcesses()
	if !ok {
		return nil, false
	}
	births := make(map[int]processCPUReading, len(procs))
	for _, proc := range procs {
		start := proc.Proc.P_starttime
		if start.Sec > 0 {
			births[int(proc.Proc.P_pid)] = processCPUReading{birth: time.Unix(start.Sec, int64(start.Usec)*1000), startTicks: uint64(start.Sec)*1_000_000 + uint64(start.Usec), parentPID: int(proc.Eproc.Ppid), parentUncertain: proc.Eproc.Ppid == 1 || darwinTraced(proc)}
		}
	}
	return births, true
}

func darwinProcesses() ([]unix.KinfoProc, bool) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	return procs, err == nil && len(procs) > 0
}

func darwinProcessCPUFractions(pids []int) (map[int]float64, bool) {
	cpu, _, ok := darwinProcessResources(pids)
	return cpu, ok
}

func darwinProcessResources(pids []int) (map[int]float64, map[int]uint64, bool) {
	if len(pids) == 0 {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	args := []string{"-o", "pid=", "-o", "pcpu=", "-o", "rss=", "-p", darwinPIDList(pids)}
	out, err := procenv.HostCommandContext(ctx, "ps", args...).Output()
	if err != nil {
		return nil, nil, false
	}
	fractions := map[int]float64{}
	memory := map[int]uint64{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		percent, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			continue
		}
		fractions[pid] = percent / 100.0
		if kib, err := strconv.ParseUint(fields[2], 10, 64); err == nil && kib <= ^uint64(0)/1024 {
			memory[pid] = kib * 1024
		}
	}
	return fractions, memory, len(fractions) > 0
}

func darwinPIDList(pids []int) string {
	parts := make([]string, 0, len(pids))
	for _, pid := range pids {
		parts = append(parts, strconv.Itoa(pid))
	}
	return strings.Join(parts, ",")
}

func sampleHost() (HostStat, error) {
	return sampleDarwinHost(func(ctx context.Context) ([]byte, error) {
		return procenv.HostCommandContext(ctx, "/usr/bin/vm_stat").Output()
	})
}

func sampleDarwinHost(readMemory func(context.Context) ([]byte, error)) (HostStat, error) {
	stat := HostStat{TotalCores: float64(runtime.NumCPU())}

	if mem, err := unix.SysctlUint64("hw.memsize"); err == nil {
		stat.TotalMemoryBytes = mem
	}
	if stat.TotalMemoryBytes == 0 {
		return stat, fmt.Errorf("wingd: hw.memsize unavailable")
	}

	if raw, err := unix.SysctlRaw("vm.loadavg"); err == nil && len(raw) >= 24 {
		ldavg := binary.LittleEndian.Uint32(raw[0:4])
		fscale := binary.LittleEndian.Uint64(raw[16:24])
		if fscale > 0 {
			stat.LoadAverage = float64(ldavg) / float64(fscale)
			stat.LoadMeasured = true
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := readMemory(ctx)
	if err != nil {
		return stat, fmt.Errorf("wingd: vm_stat: %w", err)
	}
	stat.FreeMemoryBytes, stat.MemoryMeasured = darwinFreeMemory(stat.TotalMemoryBytes, string(output))
	if !stat.MemoryMeasured {
		return stat, fmt.Errorf("wingd: vm_stat returned invalid memory counters")
	}

	return stat, nil
}

func darwinFreeMemory(total uint64, output string) (uint64, bool) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	pageText, ok := strings.CutPrefix(lines[0], "Mach Virtual Memory Statistics: (page size of ")
	if !ok {
		return 0, false
	}
	pageText, ok = strings.CutSuffix(pageText, " bytes)")
	if !ok {
		return 0, false
	}
	pageSize, err := strconv.ParseUint(pageText, 10, 64)
	if err != nil || pageSize == 0 || pageSize&(pageSize-1) != 0 || total < pageSize {
		return 0, false
	}

	var pages uint64
	seen := make(map[string]bool, 2)
	for _, line := range lines[1:] {
		name, value, found := strings.Cut(line, ":")
		if !found || (name != "Pages free" && name != "Pages inactive") {
			continue
		}
		if seen[name] {
			return 0, false
		}
		seen[name] = true
		value, found = strings.CutSuffix(strings.TrimSpace(value), ".")
		if !found {
			return 0, false
		}
		count, err := strconv.ParseUint(value, 10, 64)
		if err != nil || count > total/pageSize-pages {
			return 0, false
		}
		pages += count
	}
	if len(seen) != 2 {
		return 0, false
	}
	// safety: purgeable pages overlap VM queues; compressor pages are already excluded.
	return pages * pageSize, true
}
