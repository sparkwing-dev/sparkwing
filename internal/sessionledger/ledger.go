// Package sessionledger records the step sessions a node has started so a
// sweep outside the node can end them once the node is gone. The node
// writes a record when a command starts and removes it when the command is
// reaped; a node that dies without reaping leaves its records behind, which
// is exactly the signal the sweep acts on.
package sessionledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

// Handle names what the sweep must kill to end the session.
type Handle struct {
	// Kind is the sweep boundary: "session" on unix (the step's own
	// session, keyed by its leader) or "job" on Windows (a named Job
	// Object) -- core's own process ownership, reaped reliably -- or
	// "command", a cleanup argv a sparks library registered, run once on
	// a best-effort basis when the owner is gone.
	Kind string `json:"kind"`
	// LeaderPID is the session leader's pid; the step command itself.
	LeaderPID int `json:"leader_pid,omitempty"`
	// SessionID is the unix session id, equal to LeaderPID for a leader.
	SessionID int `json:"session_id,omitempty"`
	// LeaderBirth pins the leader's incarnation so a reused pid is never
	// signalled.
	LeaderBirth string `json:"leader_birth,omitempty"`
	// JobName names the Windows Job Object the step runs inside.
	JobName string `json:"job_name,omitempty"`
	// ID identifies a "command" handle so many cleanups from one owner do
	// not collide; ignored for session/job handles.
	ID string `json:"id,omitempty"`
	// Argv is the cleanup command a library registered for a "command"
	// handle, run once when the owner is gone. Empty for session/job.
	Argv []string `json:"argv,omitempty"`
}

// Record is one running step command and the node that owns it.
type Record struct {
	Run        string `json:"run"`
	Node       string `json:"node"`
	OwnerPID   int    `json:"owner_pid"`
	OwnerBirth string `json:"owner_birth"`
	Handle     Handle `json:"handle"`
	// Description is a safe label supplied by the registering library.
	Description string    `json:"description,omitempty"`
	StartedAt   time.Time `json:"started_at"`

	path string
}

// filename returns the path List read the record from.
func (r Record) filename() string { return r.path }

// probe answers the two platform questions a sweep asks.
type probe interface {
	// OwnerAlive reports whether the node that wrote the record still runs:
	// the pid exists and its birth token matches.
	OwnerAlive(rec Record) (bool, error)
	// Terminate ends the session the handle names. A handle whose members
	// are already gone is not an error.
	Terminate(ctx context.Context, h Handle) error
}

// Ledger is the directory of records for one sparkwing home.
type Ledger struct {
	dir   string
	probe probe
}

// Open returns the ledger at dir with the platform probe.
func Open(dir string) *Ledger {
	return &Ledger{dir: dir, probe: dispatchProbe{platform: platformProbe{}}}
}

// dispatchProbe replays registered cleanup commands and delegates session
// and job termination to the platform probe. The local controller invokes
// the sweep through doctor.
type dispatchProbe struct{ platform probe }

func (d dispatchProbe) OwnerAlive(rec Record) (bool, error) { return d.platform.OwnerAlive(rec) }

func (d dispatchProbe) Terminate(ctx context.Context, h Handle) error {
	if h.Kind == "command" {
		return runCleanupCommand(ctx, h.Argv)
	}
	return d.platform.Terminate(ctx, h)
}

func recordName(rec Record) string {
	key := rec.Handle.ID
	if key == "" {
		key = rec.Handle.JobName
	}
	if key == "" {
		key = fmt.Sprintf("%d", rec.Handle.LeaderPID)
	}
	return fmt.Sprintf("%d-%s.json", rec.OwnerPID, sanitize(key))
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
}

// Record writes rec and returns the release that removes it. The write is
// atomic so a sweep never reads a half-written record.
func (l *Ledger) Record(rec Record) (func(), error) {
	if rec.Run == "" || rec.Node == "" {
		return nil, errors.New("sessionledger: record needs a run and a node")
	}
	if rec.OwnerPID <= 1 {
		return nil, fmt.Errorf("sessionledger: owner pid %d is not a process this ledger can track", rec.OwnerPID)
	}
	if rec.StartedAt.IsZero() {
		rec.StartedAt = time.Now()
	}
	dir := filepath.Join(l.dir, sanitize(rec.Run), paths.JobDirName(rec.Node))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	final := filepath.Join(dir, recordName(rec))
	tmp, err := os.CreateTemp(dir, ".rec-*")
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	return func() { _ = os.Remove(final) }, nil
}

var errUnusableHandle = errors.New("the record names no session this system can end")

func unusableRecord(err error) error {
	return fmt.Errorf("could not use a session record: %w; repair that path, or clean up what it tracks and delete it", err)
}

// List reads every record. One that cannot be read or decoded, or that names no
// run, is reported in the error beside the records that could be used.
func (l *Ledger) List() ([]Record, error) {
	var out []Record
	var unread []error
	report := func(err error) {
		if !errors.Is(err, fs.ErrNotExist) {
			unread = append(unread, unusableRecord(err))
		}
	}
	walkErr := filepath.WalkDir(l.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			report(err)
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		// #nosec G122 -- The process-cleanup ledger lives in the local operator's private state directory.
		data, err := os.ReadFile(path)
		if err != nil {
			report(err)
			return nil
		}
		var rec Record
		if err := json.Unmarshal(data, &rec); err != nil {
			report(fmt.Errorf("decode %s: %w", path, err))
			return nil
		}
		if rec.Run == "" {
			report(fmt.Errorf("%s names no run", path))
			return nil
		}
		rec.path = path
		out = append(out, rec)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, errors.Join(append(unread, walkErr)...)
}

// Verdict is what the sweep decided for one record.
type Verdict string

const (
	// VerdictLive means the owner still runs; the record stays.
	VerdictLive Verdict = "live"
	// verdictReaped means the owner is gone and the session was ended.
	verdictReaped Verdict = "reaped"
	// VerdictWouldReap means a dry run found an orphan without ending it.
	VerdictWouldReap Verdict = "would-reap"
	// verdictFailed means the owner is gone but the session could not be
	// ended; session/job records stay for the next sweep.
	verdictFailed Verdict = "failed"
)

// Outcome contains diagnostics only. Replay handles stay private to the ledger.
type Outcome struct {
	Run, Node            string
	OwnerPID, LeaderPID  int
	JobName, Description string
	StartedAt            time.Time
	Verdict              Verdict
	Err                  error
}

// SweepOptions narrows a sweep.
type SweepOptions struct {
	// Run limits the sweep to one run's records.
	Run string
	// DryRun reports what would be reaped without killing or removing.
	DryRun bool
	// StoppedOwner limits process-handle cleanup to selected owner identities.
	StoppedOwner func(pid int, birth string) bool
}

// Sweep ends every session whose owner is gone and removes its record.
// Records whose owner still runs are left alone. An error can come with the
// outcomes of the records that were read.
func (l *Ledger) Sweep(ctx context.Context, opts SweepOptions) ([]Outcome, error) {
	records, listErr := l.List()
	var out []Outcome
	for _, rec := range records {
		if opts.Run != "" && rec.Run != opts.Run {
			continue
		}
		if opts.StoppedOwner != nil && (rec.Handle.Kind == "command" || !opts.StoppedOwner(rec.OwnerPID, rec.OwnerBirth)) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, errors.Join(listErr, err)
		}
		o := Outcome{
			Run: rec.Run, Node: rec.Node, OwnerPID: rec.OwnerPID,
			LeaderPID: rec.Handle.LeaderPID, JobName: rec.Handle.JobName,
			Description: rec.Description, StartedAt: rec.StartedAt,
		}
		if o.Description == "" {
			o.Description = "step process"
			if rec.Handle.Kind == "command" {
				o.Description = "registered cleanup"
			}
		}
		alive, err := l.probe.OwnerAlive(rec)
		switch {
		case err != nil:
			o.Verdict, o.Err = verdictFailed, err
		case alive:
			o.Verdict = VerdictLive
		case opts.DryRun:
			o.Verdict = VerdictWouldReap
		default:
			o.Err = l.probe.Terminate(ctx, rec.Handle)
			o.Verdict = verdictReaped
			if o.Err != nil {
				o.Verdict = verdictFailed
			}
			if errors.Is(o.Err, procgroup.ErrInvalidSessionIdentity) || errors.Is(o.Err, errUnusableHandle) {
				o.Err = unusableRecord(fmt.Errorf("%s: %w", rec.path, o.Err))
			}
			// A library cleanup is attempted once in doctor's environment.
			// Keep failed process handles because core owns their termination.
			if o.Err == nil || rec.Handle.Kind == "command" {
				if err := os.Remove(rec.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					o.Err = errors.Join(o.Err, fmt.Errorf("could not remove the session record, so the next cleanup handles it again until you delete it: %w", err))
				}
			}
		}
		out = append(out, o)
	}
	return out, listErr
}
