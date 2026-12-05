package store

import (
	"slices"
	"sync"
	"sync/atomic"
)

// RunWatch wakes a held read of one run's owner snapshot. Each channel closes at
// the first commit after [Store.WatchRun] that may change what that read returns.
// It sees only this process's writes, so only a store's sole writer may rely on it.
type RunWatch struct {
	// Logs closes when committed ranges, subjects, seals or run events change.
	Logs <-chan struct{}
	// Run closes when a commit wrote the run's own state: its row, a job, an
	// accepted expansion or an event.
	Run <-chan struct{}
	// Team closes when a commit wrote the state of any run of the team, which can
	// move the placement inputs of the watched run's jobs.
	Team <-chan struct{}
	// Authority closes when a commit revoked any credential.
	Authority <-chan struct{}
	release   func()
}

// Release stops the watch. A watch that is not released keeps its slot until the
// next commit that closes its channels.
func (w RunWatch) Release() {
	if w.release != nil {
		w.release()
	}
}

type signalSlot struct {
	ch      chan struct{}
	watches int
}

type runSignals struct {
	// perf: a commit takes the lock only while some watch is armed. Marks are always recorded,
	// so a commit that marked before the first watch armed still wakes it.
	watching  atomic.Int64
	mu        sync.Mutex
	runs      map[runCancellationKey]*signalSlot
	logs      map[runCancellationKey]*signalSlot
	teams     map[Team]*signalSlot
	authority *signalSlot
}

// WatchRun arms a watch for one run. Arm it before reading the snapshot it guards
// so a commit racing the read still closes a channel.
func (s *Store) WatchRun(team Team, run string) RunWatch {
	return s.watchRun(team, run, false)
}

// WatchLogs also wakes on log-only commits from this SQLite controller.
func (s *Store) WatchLogs(team Team, run string) RunWatch {
	if s.dialect != DialectSQLite {
		return RunWatch{}
	}
	return s.watchRun(team, run, true)
}

func (s *Store) watchRun(team Team, run string, logs bool) RunWatch {
	r := &s.runSignals
	r.watching.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runs == nil {
		r.runs, r.teams = map[runCancellationKey]*signalSlot{}, map[Team]*signalSlot{}
	}
	key := runCancellationKey{team, run}
	runSlot, teamSlot := watchSlot(r.runs, key), watchSlot(r.teams, team)
	var logSlot *signalSlot
	var logChannel <-chan struct{}
	if logs {
		if r.logs == nil {
			r.logs = make(map[runCancellationKey]*signalSlot)
		}
		logSlot = watchSlot(r.logs, key)
		logChannel = logSlot.ch
	}
	if r.authority == nil {
		r.authority = &signalSlot{ch: make(chan struct{})}
	}
	authority := r.authority
	authority.watches++
	var once sync.Once
	return RunWatch{Run: runSlot.ch, Team: teamSlot.ch, Authority: authority.ch, Logs: logChannel, release: func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			unwatchSlot(r.runs, key, runSlot)
			unwatchSlot(r.teams, team, teamSlot)
			if logSlot != nil {
				unwatchSlot(r.logs, key, logSlot)
			}
			if authority.watches--; authority.watches == 0 && r.authority == authority {
				r.authority = nil
			}
			r.watching.Add(-1)
		})
	}}
}

func watchSlot[K comparable](slots map[K]*signalSlot, key K) *signalSlot {
	slot := slots[key]
	if slot == nil {
		slot = &signalSlot{ch: make(chan struct{})}
		slots[key] = slot
	}
	slot.watches++
	return slot
}

func unwatchSlot[K comparable](slots map[K]*signalSlot, key K, slot *signalSlot) {
	if slot.watches--; slot.watches == 0 && slots[key] == slot {
		delete(slots, key)
	}
}

func (r *runSignals) fire(runs, logs []runCancellationKey, authority bool) {
	if len(runs) == 0 && len(logs) == 0 && !authority || r.watching.Load() == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, key := range runs {
		if slot := r.runs[key]; slot != nil {
			close(slot.ch)
			delete(r.runs, key)
		}
		if slot := r.teams[key.team]; slot != nil {
			close(slot.ch)
			delete(r.teams, key.team)
		}
	}
	for _, key := range logs {
		if slot := r.logs[key]; slot != nil {
			close(slot.ch)
			delete(r.logs, key)
		}
	}
	if authority && r.authority != nil {
		close(r.authority.ch)
		r.authority = nil
	}
}

func (t *storeTx) noteRunChange(team Team, run string) {
	key := runCancellationKey{team, run}
	if !slices.Contains(t.changedRuns, key) {
		t.changedRuns = append(t.changedRuns, key)
	}
}

func (t *storeTx) noteLogChange(team Team, run string) {
	if t.dialect != DialectSQLite {
		return
	}
	key := runCancellationKey{team, run}
	if !slices.Contains(t.changedLogs, key) {
		t.changedLogs = append(t.changedLogs, key)
	}
}

func (t *storeTx) noteRevocation() {
	t.revoked = true
}
