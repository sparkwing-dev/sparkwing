package wingd

import (
	"errors"
	"fmt"
	"io/fs"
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
	lastUsage map[string]uint64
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

func (s *containerSensor) capacityLimits() (cores float64, memBytes uint64, err error) {
	if s == nil {
		return 0, 0, nil
	}
	cores, memBytes, err = s.v2Limits("self")
	if err == nil && cores == 0 && memBytes == 0 {
		return s.capacityV1()
	}
	return cores, memBytes, err
}

func (s *containerSensor) processLimits(pid int) (cores float64, memBytes uint64, err error) {
	return s.v2Limits(strconv.Itoa(pid))
}

func (s *containerSensor) v2Limits(process string) (cores float64, memBytes uint64, err error) {
	dirs, err := s.v2Ancestry(process)
	if err != nil {
		return 0, 0, err
	}
	// safety: a limit on any ancestor binds this process, so a systemd slice
	// that caps the service's parent is read as well as the leaf.
	for _, dir := range dirs {
		c, err := v2Cores(dir)
		if err != nil {
			return 0, 0, err
		}
		if c > 0 && (cores == 0 || c < cores) {
			cores = c
		}
		memory, err := readCgroup(dir, "memory.max")
		if err != nil {
			return 0, 0, err
		}
		if m, ok := parseMemMax(memory); ok && (memBytes == 0 || m < memBytes) {
			memBytes = m
		}
	}
	return cores, memBytes, nil
}

func v2Cores(dir string) (float64, error) {
	quota, err := readCgroup(dir, "cpu.max")
	if err != nil {
		return 0, err
	}
	cpuset, err := readCgroup(dir, "cpuset.cpus.effective")
	if err != nil {
		return 0, err
	}
	cores, _ := parseCPUMax(quota)
	if n, ok := parseCpuset(cpuset); ok && (cores == 0 || float64(n) < cores) {
		cores = float64(n)
	}
	return cores, nil
}

func (s *containerSensor) arbitratedCores(hostCores float64) float64 {
	// safety: this is the capacity the kernel lets these runs use, which a
	// sampler bounds an unjustified figure against. No tree here can run more.
	if s == nil {
		return hostCores
	}
	if cores, _, err := s.capacityLimits(); err == nil && cores > 0 && cores < hostCores {
		return cores
	}
	return hostCores
}

func (s *containerSensor) apply(stat HostStat) (HostStat, error) {
	if s == nil {
		return stat, nil
	}
	cores, memBytes, err := s.capacityLimits()
	if err != nil {
		return HostStat{}, err
	}
	coresClamped := cores > 0 && cores < stat.TotalCores
	memClamped := memBytes > 0 && memBytes < stat.TotalMemoryBytes
	if coresClamped {
		stat.TotalCores = cores
	}
	if memClamped {
		stat.TotalMemoryBytes = memBytes
	}
	if coresClamped {
		if free, ok := s.freeCores(); ok {
			stat.LoadAverage = stat.TotalCores - min(stat.TotalCores, free)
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
	return stat, nil
}

func (s *containerSensor) v2Ancestry(process string) ([]string, error) {
	content, err := readCgroup(s.root, "proc", process, "cgroup")
	if err != nil {
		return nil, err
	}
	rel, ok := cgroupV2Path(content)
	if !ok {
		return nil, nil
	}
	base := filepath.Join(s.root, "sys", "fs", "cgroup")
	var dirs []string
	for dir := filepath.Join(base, rel); strings.HasPrefix(dir, base); dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
		if dir == base {
			break
		}
	}
	return dirs, nil
}

func (s *containerSensor) capacityV1() (cores float64, memBytes uint64, err error) {
	content, err := readCgroup(s.root, "proc", "self", "cgroup")
	if err != nil {
		return 0, 0, err
	}
	base := filepath.Join(s.root, "sys", "fs", "cgroup")
	if p, ok := cgroupV1Path(content, "cpu"); ok {
		for _, ctl := range []string{"cpu", "cpu,cpuacct"} {
			dir := filepath.Join(base, ctl, p)
			rawQuota, err := readCgroup(dir, "cpu.cfs_quota_us")
			if err != nil {
				return 0, 0, err
			}
			rawPeriod, err := readCgroup(dir, "cpu.cfs_period_us")
			if err != nil {
				return 0, 0, err
			}
			quota, qok := parseInt(rawQuota)
			period, pok := parseInt(rawPeriod)
			if qok && pok && quota > 0 && period > 0 {
				cores = float64(quota) / float64(period)
				break
			}
		}
	}
	if p, ok := cgroupV1Path(content, "memory"); ok {
		limit, err := readCgroup(base, "memory", p, "memory.limit_in_bytes")
		if err != nil {
			return 0, 0, err
		}
		if m, ok := parseMemMax(limit); ok {
			memBytes = m
		}
	}
	return cores, memBytes, nil
}

func (s *containerSensor) freeCores() (free float64, ok bool) {
	caps, usage := map[string]float64{}, map[string]uint64{}
	dirs, err := s.v2Ancestry("self")
	if err != nil {
		return 0, false
	}
	for _, dir := range dirs {
		used, measured := parseStat(readWholeFile(filepath.Join(dir, "cpu.stat")), "usage_usec")
		if !measured {
			continue
		}
		usage[dir] = used
		if c, err := v2Cores(dir); err == nil && c > 0 {
			caps[dir] = c
		}
	}
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	last, dt := s.lastUsage, now.Sub(s.lastAt).Seconds()
	s.lastUsage, s.lastAt = usage, now
	for dir, c := range caps {
		before, had := last[dir]
		if !had || dt <= 0 || usage[dir] < before {
			continue
		}
		left := max(0, c-float64(usage[dir]-before)/1e6/dt)
		if !ok || left < free {
			free, ok = left, true
		}
	}
	return free, ok
}

func (s *containerSensor) freeMemory() (free uint64, ok bool) {
	dirs, err := s.v2Ancestry("self")
	if err != nil {
		return 0, false
	}
	for _, dir := range dirs {
		limit, limited := parseMemMax(readWholeFile(filepath.Join(dir, "memory.max")))
		used, measured := parseUint(readWholeFile(filepath.Join(dir, "memory.current")))
		if !limited || !measured {
			continue
		}
		// safety: the kernel drops inactive file cache before it runs out of memory, so counting it as used would
		// hold jobs back after a build that only read many files.
		reclaimable, _ := parseStat(readWholeFile(filepath.Join(dir, "memory.stat")), "inactive_file")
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

func readCgroup(path ...string) (string, error) {
	data, err := os.ReadFile(filepath.Join(path...))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read container limit: %w", err)
	}
	return string(data), nil
}

func readWholeFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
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
