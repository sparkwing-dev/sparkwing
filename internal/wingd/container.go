package wingd

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type containerSensor struct {
	root string
	now  func() time.Time

	mu        sync.Mutex
	haveUsage bool
	lastUsage uint64
	lastAt    time.Time
}

func newContainerSensor(root string) *containerSensor {
	if root == "" {
		root = "/"
	}
	return &containerSensor{root: root, now: time.Now}
}

func containerSensorFor(cfg Config) *containerSensor {
	switch {
	case cfg.ContainerRoot != "":
		return newContainerSensor(cfg.ContainerRoot)
	case cfg.Sampler == nil:
		return newContainerSensor("/")
	default:
		return nil
	}
}

func (s *containerSensor) capacityLimits() (cores float64, memBytes uint64) {
	if s == nil {
		return 0, 0
	}
	cores, memBytes = s.v2Limits("self")
	if cores == 0 && memBytes == 0 {
		cores, memBytes = s.capacityV1()
	}
	return cores, memBytes
}

func (s *containerSensor) processLimits(pid int) (cores float64, memBytes uint64) {
	return s.v2Limits(strconv.Itoa(pid))
}

func (s *containerSensor) v2Limits(process string) (cores float64, memBytes uint64) {
	// safety: a limit on any ancestor binds this process, so a systemd slice
	// that caps the service's parent is read as well as the leaf.
	for _, dir := range s.v2Ancestry(process) {
		if c := s.v2Cores(dir); c > 0 && (cores == 0 || c < cores) {
			cores = c
		}
		if m, ok := parseMemMax(s.readTrim(filepath.Join(dir, "memory.max"))); ok && (memBytes == 0 || m < memBytes) {
			memBytes = m
		}
	}
	return cores, memBytes
}

func (s *containerSensor) v2Cores(dir string) float64 {
	cores, _ := parseCPUMax(s.readTrim(filepath.Join(dir, "cpu.max")))
	if n, ok := parseCpuset(s.readTrim(filepath.Join(dir, "cpuset.cpus.effective"))); ok && (cores == 0 || float64(n) < cores) {
		cores = float64(n)
	}
	return cores
}

func (s *containerSensor) arbitratedCores(hostCores float64) float64 {
	// safety: this is the capacity the kernel lets these runs use, which a
	// sampler bounds an unjustified figure against. No tree here can run more.
	if s == nil {
		return hostCores
	}
	if cores, _ := s.capacityLimits(); cores > 0 && cores < hostCores {
		return cores
	}
	return hostCores
}

func (s *containerSensor) apply(stat HostStat) HostStat {
	if s == nil {
		return stat
	}
	cores, memBytes := s.capacityLimits()
	coresClamped := cores > 0 && cores < stat.TotalCores
	memClamped := memBytes > 0 && memBytes < stat.TotalMemoryBytes
	if coresClamped {
		stat.TotalCores = cores
	}
	if memClamped {
		stat.TotalMemoryBytes = memBytes
	}
	if coresClamped {
		if load, ok := s.cpuUsageCores(); ok {
			stat.LoadAverage = load
			stat.LoadMeasured = true
		}
	}
	if memClamped {
		if free, ok := s.freeMemory(); ok {
			stat.FreeMemoryBytes = free
			stat.MemoryMeasured = true
		}
	}
	if stat.FreeMemoryBytes > stat.TotalMemoryBytes {
		stat.FreeMemoryBytes = stat.TotalMemoryBytes
	}
	return stat
}

func (s *containerSensor) v2Ancestry(process string) []string {
	rel, ok := cgroupV2Path(s.readFile(filepath.Join("proc", process, "cgroup")))
	if !ok {
		return nil
	}
	base := filepath.Join(s.root, "sys", "fs", "cgroup")
	var dirs []string
	for dir := filepath.Join(base, rel); strings.HasPrefix(dir, base); dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
		if dir == base {
			break
		}
	}
	return dirs
}

func (s *containerSensor) capacityV1() (cores float64, memBytes uint64) {
	content := s.readFile(filepath.Join("proc", "self", "cgroup"))
	base := filepath.Join(s.root, "sys", "fs", "cgroup")
	if p, ok := cgroupV1Path(content, "cpu"); ok {
		for _, ctl := range []string{"cpu", "cpu,cpuacct"} {
			dir := filepath.Join(base, ctl, p)
			quota, qok := parseInt(s.readTrim(filepath.Join(dir, "cpu.cfs_quota_us")))
			period, pok := parseInt(s.readTrim(filepath.Join(dir, "cpu.cfs_period_us")))
			if qok && pok && quota > 0 && period > 0 {
				cores = float64(quota) / float64(period)
				break
			}
		}
	}
	if p, ok := cgroupV1Path(content, "memory"); ok {
		dir := filepath.Join(base, "memory", p)
		if m, ok := parseMemMax(s.readTrim(filepath.Join(dir, "memory.limit_in_bytes"))); ok {
			memBytes = m
		}
	}
	return cores, memBytes
}

func (s *containerSensor) cpuUsageCores() (float64, bool) {
	// safety: a cap counts everything under its directory, so the rate comes from the outermost directory with the
	// tightest one; the service's own directory misses what its siblings use.
	var dir string
	var tightest float64
	for _, d := range s.v2Ancestry("self") {
		if c := s.v2Cores(d); c > 0 && (tightest == 0 || c <= tightest) {
			dir, tightest = d, c
		}
	}
	if dir == "" {
		return 0, false
	}
	usage, ok := parseStat(s.readWhole(filepath.Join(dir, "cpu.stat")), "usage_usec")
	if !ok {
		return 0, false
	}
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, prevAt, had := s.lastUsage, s.lastAt, s.haveUsage
	s.lastUsage, s.lastAt, s.haveUsage = usage, now, true
	if !had {
		return 0, false
	}
	dt := now.Sub(prevAt).Seconds()
	if dt <= 0 || usage < prev {
		return 0, false
	}
	return float64(usage-prev) / 1e6 / dt, true
}

func (s *containerSensor) freeMemory() (free uint64, ok bool) {
	// safety: an ancestor's limit also counts what its other children use, so the least any limit leaves is free.
	for _, dir := range s.v2Ancestry("self") {
		limit, limited := parseMemMax(s.readTrim(filepath.Join(dir, "memory.max")))
		used, measured := parseUint(s.readTrim(filepath.Join(dir, "memory.current")))
		if !limited || !measured {
			continue
		}
		// safety: the kernel drops inactive file cache before it runs out of memory, so counting it as used would
		// hold jobs back after a build that only read many files.
		reclaimable, _ := parseStat(s.readWhole(filepath.Join(dir, "memory.stat")), "inactive_file")
		used -= min(used, reclaimable)
		if left := limit - min(limit, used); !ok || left < free {
			free, ok = left, true
		}
	}
	return free, ok
}

func (s *containerSensor) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *containerSensor) readFile(rel string) string {
	return readWholeFile(filepath.Join(s.root, rel))
}

func (s *containerSensor) readWhole(path string) string {
	return readWholeFile(path)
}

func readWholeFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func (s *containerSensor) readTrim(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func cgroupV2Path(content string) (string, bool) {
	for _, line := range strings.Split(content, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) == 3 && parts[0] == "0" && parts[1] == "" {
			return parts[2], true
		}
	}
	return "", false
}

func cgroupV1Path(content, controller string) (string, bool) {
	for _, line := range strings.Split(content, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		for _, c := range strings.Split(parts[1], ",") {
			if c == controller {
				return parts[2], true
			}
		}
	}
	return "", false
}

func parseCPUMax(content string) (float64, bool) {
	fields := strings.Fields(content)
	if len(fields) == 0 || fields[0] == "max" {
		return 0, false
	}
	quota, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || quota <= 0 {
		return 0, false
	}
	period := float64(cgroupCPUPeriodUS)
	if len(fields) >= 2 {
		p, err := strconv.ParseFloat(fields[1], 64)
		if err != nil || p <= 0 {
			return 0, false
		}
		period = p
	}
	return quota / period, true
}

const cgroupUnlimitedMem = uint64(1) << 62

func parseMemMax(content string) (uint64, bool) {
	content = strings.TrimSpace(content)
	if content == "" || content == "max" {
		return 0, false
	}
	v, err := strconv.ParseUint(content, 10, 64)
	if err != nil || v == 0 || v >= cgroupUnlimitedMem {
		return 0, false
	}
	return v, true
}

func parseCpuset(content string) (int, bool) {
	content = strings.TrimSpace(content)
	if content == "" {
		return 0, false
	}
	total := 0
	for _, part := range strings.Split(content, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi, isRange := strings.Cut(part, "-")
		if !isRange {
			if _, err := strconv.Atoi(part); err != nil {
				return 0, false
			}
			total++
			continue
		}
		start, err1 := strconv.Atoi(strings.TrimSpace(lo))
		end, err2 := strconv.Atoi(strings.TrimSpace(hi))
		if err1 != nil || err2 != nil || end < start {
			return 0, false
		}
		total += end - start + 1
	}
	if total == 0 {
		return 0, false
	}
	return total, true
}

func parseStat(content, key string) (uint64, bool) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == key {
			return parseUint(fields[1])
		}
	}
	return 0, false
}

func parseUint(s string) (uint64, bool) {
	v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func parseInt(s string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
