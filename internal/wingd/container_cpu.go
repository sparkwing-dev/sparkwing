package wingd

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type quotaCounter struct {
	at   time.Time
	usec uint64
}

type cpuLimitReading struct {
	cores, busy float64
	measured    bool
}

type cpuScopeReading struct {
	host   float64
	limits []cpuLimitReading
}

// safety: A process counter has a job identity; a quota counter has a cgroup identity.
// Their overlap is bounded by the two totals even when a job moves between cgroups.
func (s cpuScopeReading) externalBounds(capacity, hostBusy, known, upper float64) (float64, float64) {
	pressure := func(limit, outside float64) float64 {
		return min(capacity, max(0, capacity-limit+outside))
	}
	low, high := pressure(s.host, known), pressure(s.host, upper)
	for _, limit := range s.limits {
		lower, maxOutside := 0.0, upper
		if limit.measured && limit.busy > hostBusy {
			// safety: Host ticks and cgroup time have independent clocks. When
			// their totals disagree, the host cannot bound work inside the group.
			maxOutside = limit.busy
		} else if limit.measured {
			maxOutside = min(upper, limit.busy)
			lower = max(0, known-max(0, hostBusy-limit.busy))
		}
		low = max(low, pressure(limit.cores, min(lower, maxOutside)))
		high = max(high, pressure(limit.cores, maxOutside))
	}
	return low, high
}

func (s *containerSensor) readCPUScopes(host, capacity float64) *cpuScopeReading {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	reading := &cpuScopeReading{host: host}
	next := map[string]quotaCounter{}
	sets := map[string]cpuTotals{}
	var ticks map[int]cpuTotals
	tightest := host
	add := func(path string, cores float64, usec uint64, readable bool) {
		if cores > host {
			return
		}
		tightest = min(tightest, cores)
		row := cpuLimitReading{cores: cores}
		if readable {
			previous, seen := s.quotaCounters[path]
			next[path] = quotaCounter{now, usec}
			if seen && now.After(previous.at) && usec >= previous.usec {
				row.measured = true
				row.busy = float64(usec-previous.usec) / 1e6 / now.Sub(previous.at).Seconds()
			}
		}
		reading.limits = append(reading.limits, row)
	}
	addSet := func(mask string) {
		count, ok := parseCpuset(mask)
		if !ok || float64(count) >= host {
			return
		}
		if ticks == nil {
			ticks = perCPUTicks(s.readFile(filepath.Join("proc", "stat")))
		}
		row := cpuLimitReading{cores: float64(count)}
		if curr, ok := ticksForCPUSet(ticks, mask); ok {
			if prev, seen := s.setCounters[mask]; seen {
				row.busy, row.measured = busyCoresFromTotals(prev, curr, row.cores)
			}
			sets[mask] = curr
		}
		tightest = min(tightest, row.cores)
		reading.limits = append(reading.limits, row)
	}
	for _, dir := range s.v2Ancestry("self") {
		if cores, ok := parseCPUMax(s.readTrim(filepath.Join(dir, "cpu.max"))); ok {
			path := filepath.Join(dir, "cpu.stat")
			usec, ok := parseUsageUsec(s.readWhole(path))
			add(path, cores, usec, ok)
		}
		addSet(s.readTrim(filepath.Join(dir, "cpuset.cpus.effective")))
	}
	for _, line := range strings.Split(s.readFile(filepath.Join("proc", "self", "status")), "\n") {
		if mask, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
			addSet(strings.TrimSpace(mask))
			break
		}
	}
	// safety: A separate v1 cpuacct hierarchy need not contain the same tasks as cpu.
	// Only a co-mounted accounting counter proves usage under the quota.
	s.v1CPUQuotas(s.readFile(filepath.Join("proc", "self", "cgroup")), func(dir string, cores float64) {
		path := filepath.Join(dir, "cpuacct.usage")
		nsec, ok := parseUint(s.readWhole(path))
		add(path, cores, nsec/1000, ok)
	})
	if tightest > capacity {
		add("", capacity, 0, false)
	}
	s.quotaCounters = next
	s.setCounters = sets
	return reading
}

func perCPUTicks(data string) map[int]cpuTotals {
	out := map[int]cpuTotals{}
	for line := range strings.SplitSeq(data, "\n") {
		label, fields, ok := strings.Cut(line, " ")
		number, cpu := strings.CutPrefix(label, "cpu")
		if !ok || !cpu || number == "" {
			continue
		}
		id, err := strconv.Atoi(number)
		if t, ok := parseProcStatCPU("cpu " + fields); ok && err == nil {
			out[id] = t
		}
	}
	return out
}

func ticksForCPUSet(ticks map[int]cpuTotals, mask string) (cpuTotals, bool) {
	var result cpuTotals
	for part := range strings.SplitSeq(mask, ",") {
		first, last, span := strings.Cut(part, "-")
		lo, err := strconv.Atoi(first)
		if err != nil || lo < 0 {
			return cpuTotals{}, false
		}
		hi := lo
		if span {
			hi, err = strconv.Atoi(last)
		}
		if err != nil || hi < lo || hi-lo >= len(ticks) {
			return cpuTotals{}, false
		}
		for id := lo; ; id++ {
			t, ok := ticks[id]
			if !ok {
				return cpuTotals{}, false
			}
			result.busy += t.busy
			result.total += t.total
			if id == hi {
				break
			}
		}
	}
	return result, true
}

func (s *containerSensor) v1CPUQuotas(content string, visit func(string, float64)) {
	rel, ok := cgroupV1Path(content, "cpu")
	if !ok {
		return
	}
	for _, mount := range []string{"cpu,cpuacct", "cpuacct,cpu", "cpu"} {
		base := filepath.Join(s.root, "sys", "fs", "cgroup", mount)
		for dir := filepath.Join(base, filepath.Clean("/"+rel)); ; dir = filepath.Dir(dir) {
			quota, qok := parseInt(s.readTrim(filepath.Join(dir, "cpu.cfs_quota_us")))
			period, pok := parseInt(s.readTrim(filepath.Join(dir, "cpu.cfs_period_us")))
			if qok && pok && quota > 0 && period > 0 {
				visit(dir, float64(quota)/float64(period))
			}
			if dir == base {
				break
			}
		}
	}
}
