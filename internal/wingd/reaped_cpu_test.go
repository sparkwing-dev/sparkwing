package wingd

import (
	"maps"
	"testing"
	"time"
)

func TestReapedCPUTransfers(t *testing.T) {
	start := time.Unix(100, 0).UTC()
	end := start.Add(time.Second)
	born := start.Add(-time.Hour)
	parentID := processIdentity{1, 10}
	parent := processCPUReading{startTicks: 10, birth: born, owner: 1, ownerSince: born, reapedSeconds: 8}
	later := parent
	later.reapedSeconds += 1
	child := processCPUReading{parentPID: 1, parentStartTicks: 10, startTicks: 11, birth: born.Add(time.Second), cpuSeconds: .25, reapedSeconds: .25, owner: 1, ownerSince: born}
	before := map[int]processCPUReading{1: parent, 2: child}
	after := map[int]processCPUReading{1: later}
	terminal := commandExit{PID: 2, StartTicks: 11, Owner: 1, HeldSince: born, Birth: child.birth, Finished: end, Seconds: .5, reapedSeconds: .5, parentChain: []processIdentity{parentID}}
	check := func(t *testing.T, left, right map[int]processCPUReading, exits []commandExit, want float64) {
		t.Helper()
		got, shared := reapedCPUInterval(left, right, exits, start, end, 4, []OwnedRoot{{PID: 1, HeldSince: born, custody: &familyCustody{since: born}, familyObservedSince: born}})
		if shared != 0 {
			t.Fatalf("unexpected aggregate-only credit %v", shared)
		}
		for owner, v := range got {
			if owner != (processLease{1, born}) || v != want {
				t.Fatalf("reaped CPU %v, want %v for original lease", got, want)
			}
		}
		if got[processLease{1, born}] != want {
			t.Fatalf("reaped CPU %v, want %v", got, want)
		}
	}
	t.Run("disappeared child", func(t *testing.T) { check(t, before, after, nil, .5) })
	t.Run("nested receipt", func(t *testing.T) { check(t, before, after, []commandExit{terminal}, .25) })
	t.Run("adopting parent receipt", func(t *testing.T) {
		adopter := terminal
		adopter.familyUncertain = true
		check(t, before, after, []commandExit{adopter}, 0)
		if used, ok := adopter.intervalCPU(start, child.cpuSeconds, true); !ok || used != .25 {
			t.Fatalf("own CPU on receipt %.3f, measured=%v", used, ok)
		}
	})
	t.Run("nested receipt and earlier grandchild sample", func(t *testing.T) {
		left := maps.Clone(before)
		left[3] = processCPUReading{parentPID: 2, parentStartTicks: 11, startTicks: 12, birth: child.birth.Add(time.Second), cpuSeconds: .125, owner: 1, ownerSince: born}
		check(t, left, after, []commandExit{terminal}, .125)
	})
	t.Run("cross lease without final usage", func(t *testing.T) {
		left := maps.Clone(before)
		other := child
		other.owner = 2
		left[2] = other
		got, shared := reapedCPUInterval(left, after, nil, start, end, 4, []OwnedRoot{{PID: 1, HeldSince: born, custody: &familyCustody{since: born}, familyObservedSince: born}})
		if len(got) != 0 || shared != .5 {
			t.Fatalf("cross-lease rollup %v and %.3f aggregate only, want .5 total only", got, shared)
		}
	})
	t.Run("unlinked receipt bounds possible overlap", func(t *testing.T) {
		other := commandExit{PID: 7, StartTicks: 17, Owner: 1, HeldSince: born, Birth: start, Finished: end, Seconds: .25}
		check(t, before, after, []commandExit{other}, .25)
	})
	t.Run("cycle among unrelated departed processes", func(t *testing.T) {
		left := maps.Clone(before)
		left[3] = processCPUReading{parentPID: 4, parentStartTicks: 14, startTicks: 13}
		left[4] = processCPUReading{parentPID: 3, parentStartTicks: 13, startTicks: 14}
		check(t, left, after, nil, .5)
	})
	t.Run("restore truncates unknown ownership history", func(t *testing.T) {
		root := OwnedRoot{PID: 1, HeldSince: born, custody: &familyCustody{since: start}, familyObservedSince: start, scope: &jobCPUScope{}}
		owned, shared := reapedCPUInterval(before, after, nil, start, end, 4, []OwnedRoot{root})
		if len(owned) != 0 || shared != 0 || !root.scope.partial {
			t.Fatalf("pre-restore family CPU: %v owned, %f aggregate, partial=%v", owned, shared, root.scope.partial)
		}
	})
	t.Run("unstable census", func(t *testing.T) {
		left := maps.Clone(before)
		invalid := parent
		invalid.reapsUncertain = true
		left[1] = invalid
		check(t, left, after, nil, 0)
	})
	t.Run("late receipt after sampling a zombie", func(t *testing.T) {
		left := maps.Clone(before)
		zombie := child
		zombie.cpuSeconds = terminal.Seconds
		zombie.reapedSeconds = terminal.reapedSeconds
		left[2] = zombie
		late := terminal
		late.Finished = start.Add(-time.Millisecond)
		check(t, left, after, []commandExit{late}, 0)
	})
	t.Run("parent is a new lease", func(t *testing.T) {
		right := maps.Clone(after)
		changed := later
		changed.ownerSince = start
		right[1] = changed
		check(t, before, right, nil, 0)
	})
	t.Run("child orphaned before parent exits", func(t *testing.T) {
		live := child
		live.parentPID = 7
		live.parentStartTicks = 9
		live.owner = 0
		check(t, before, map[int]processCPUReading{2: live}, nil, 0)
	})
}
