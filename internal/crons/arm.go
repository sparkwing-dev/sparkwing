package crons

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/cronspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

const pinnedBinaryName = "pipeline"

type Proof struct {
	Binary   string
	Identity string
	Release  func() error
}

type Prover func(ctx context.Context, repoRoot, pipeline string) (Proof, error)

type ArmOptions struct {
	Only   []string
	Follow bool
	Prove  Prover
}

type ArmReport struct {
	Armed       int                  `json:"armed"`
	Refreshed   int                  `json:"refreshed"`
	Withdrawn   int                  `json:"withdrawn"`
	Schedules   []store.CronSchedule `json:"schedules,omitempty"`
	Withdrawals []string             `json:"withdrawals,omitempty"`
	Controller  []string             `json:"controller,omitempty"`
	Rebased     []Rebase             `json:"rebased,omitempty"`
}

type Rebase struct {
	Schedule string                `json:"schedule"`
	Name     string                `json:"name"`
	From     store.CronDeclaration `json:"from"`
	To       store.CronDeclaration `json:"to"`
}

func (s *Service) Arm(ctx context.Context, repoRoot string, opts ArmOptions) (ArmReport, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return ArmReport{}, fmt.Errorf("resolve %s: %w", repoRoot, err)
	}
	declared, err := s.declaredSchedules(root)
	if err != nil {
		return ArmReport{}, err
	}
	return s.armDeclared(ctx, root, declared, opts, true, nil, nil)
}

func (s *Service) armDeclared(ctx context.Context, root string, declared []Declared, opts ArmOptions, replace bool, beforeArm func(Declared) error, commit func([]store.CronSchedule) (ArmReport, error)) (_ ArmReport, err error) {
	selected, err := selectDeclared(declared, opts.Only, root)
	if err != nil {
		return ArmReport{}, err
	}

	var report ArmReport
	var locals []Declared
	for _, d := range selected {
		if d.local() {
			locals = append(locals, d)
			continue
		}
		report.Controller = append(report.Controller, d.displayName())
	}

	proofs, err := s.proveAll(ctx, root, locals, opts.Prove)
	if err != nil {
		return ArmReport{}, err
	}
	defer func() { err = errors.Join(err, releaseProofs(proofs)) }()
	head := ""
	if !opts.Follow && len(proofs) > 0 {
		head = readCheckout(ctx, root).head
	}

	now := s.now()
	var prepared []store.CronSchedule
	for _, d := range locals {
		lock := store.CronLock{}
		if proof, pinned := proofs[d.Pipeline]; pinned && !opts.Follow {
			lock, err = s.pin(d.ID(), head, proof)
			if err != nil {
				return report, fmt.Errorf("%s: %w", d.displayName(), err)
			}
		}
		row, rerr := scheduleRow(d, lock, s.ArmedBy, now)
		if rerr != nil {
			return report, fmt.Errorf("%s: %w", d.displayName(), rerr)
		}
		if beforeArm != nil {
			if err := beforeArm(d); err != nil {
				return report, err
			}
		}
		if commit != nil {
			prepared = append(prepared, row)
			continue
		}
		hadPin := s.pinnedBefore(ctx, d.ID())
		stored, created, aerr := s.Schedules.ArmCronSchedule(ctx, row)
		if aerr != nil {
			return report, aerr
		}
		if lock.Binary == "" && hadPin {
			if perr := s.removePin(d.ID()); perr != nil {
				return report, fmt.Errorf("%s: drop the pinned binary: %w", d.displayName(), perr)
			}
		}
		if created {
			report.Armed++
		} else {
			report.Refreshed++
		}
		if rebased, berr := s.rebaseOverride(ctx, stored, now, &report); berr != nil {
			return report, berr
		} else if rebased != nil {
			stored = *rebased
		}
		report.Schedules = append(report.Schedules, stored)
	}

	if commit != nil {
		return commit(prepared)
	}
	if replace {
		if err := s.withdrawUndeclared(ctx, root, declared, now, &report); err != nil {
			return report, err
		}
	}
	sort.Strings(report.Withdrawals)
	return report, nil
}

func selectDeclared(declared []Declared, only []string, root string) ([]Declared, error) {
	if len(only) == 0 {
		return declared, nil
	}
	var out []Declared
	for _, want := range only {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		var matched []Declared
		for _, d := range declared {
			if d.Pipeline == want || d.selector() == want {
				matched = append(matched, d)
			}
		}
		if len(matched) == 0 {
			return nil, fmt.Errorf("--only %s: %s declares no schedule by that name; it declares %s",
				want, root, declaredNames(declared))
		}
		out = append(out, matched...)
	}
	return out, nil
}

func declaredNames(declared []Declared) string {
	if len(declared) == 0 {
		return "none"
	}
	names := make([]string, 0, len(declared))
	for _, d := range declared {
		names = append(names, d.selector())
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func (s *Service) proveAll(ctx context.Context, root string, locals []Declared, prove Prover) (map[string]Proof, error) {
	if prove == nil {
		return nil, nil
	}
	proofs := map[string]Proof{}
	for _, d := range locals {
		if _, done := proofs[d.Pipeline]; done {
			continue
		}
		proof, err := prove(ctx, root, d.Pipeline)
		if err != nil {
			if proof.Release != nil {
				err = errors.Join(err, proof.Release())
			}
			err = errors.Join(err, releaseProofs(proofs))
			return nil, fmt.Errorf("%s does not compile, so nothing in %s was armed: %w",
				d.Pipeline, root, err)
		}
		proofs[d.Pipeline] = proof
	}
	return proofs, nil
}

func (s *Service) rebaseOverride(
	ctx context.Context, stored store.CronSchedule, now time.Time, report *ArmReport,
) (*store.CronSchedule, error) {
	if stored.Override == nil || !overrideStale(stored) {
		return nil, nil
	}
	override := *stored.Override
	was := override.Base
	override.Base = stored.Declaration()
	if err := s.Schedules.SetCronOverride(ctx, stored.ID, override); err != nil {
		return nil, fmt.Errorf("%s: rebase the override onto the new declaration: %w", DisplayName(stored), err)
	}
	stored.Override = &override
	report.Rebased = append(report.Rebased, Rebase{
		Schedule: stored.ID, Name: DisplayName(stored), From: was, To: override.Base,
	})
	return &stored, nil
}

func (s *Service) withdrawUndeclared(
	ctx context.Context, root string, declared []Declared, now time.Time, report *ArmReport,
) error {
	keep := make(map[string]bool, len(declared))
	for _, d := range declared {
		if d.local() {
			keep[d.ID()] = true
		}
	}
	existing, err := s.Schedules.ListCronSchedules(ctx)
	if err != nil {
		return err
	}
	for _, sched := range existing {
		if sched.RepoPath != root || keep[sched.ID] || !sched.Declared {
			continue
		}
		if err := s.Schedules.SetCronScheduleDeclared(ctx, sched.ID, false); err != nil {
			return err
		}
		report.Withdrawn++
		report.Withdrawals = append(report.Withdrawals, DisplayName(sched))
	}
	return nil
}

func (s *Service) pin(id, head string, proof Proof) (store.CronLock, error) {
	if proof.Binary == "" && proof.Identity == "" {
		return store.CronLock{}, nil
	}
	if s.PinRoot == "" {
		return store.CronLock{}, errors.New("no directory is configured to hold pinned pipeline binaries")
	}
	dir := filepath.Join(s.PinRoot, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return store.CronLock{}, fmt.Errorf("make %s: %w", dir, err)
	}
	dest := filepath.Join(dir, pinnedBinaryName)
	if proof.Identity != "" {
		dest = filepath.Join(dir, preparedPinName)
		staged, err := os.CreateTemp(dir, "entry-*")
		if err != nil {
			return store.CronLock{}, err
		}
		name := staged.Name()
		defer discardStaged(name)
		_, writeErr := staged.WriteString(preparedPinPrefix + proof.Identity)
		if err := errors.Join(writeErr, staged.Close()); err != nil {
			return store.CronLock{}, err
		}
		if err := os.Rename(name, dest); err != nil {
			return store.CronLock{}, err
		}
	} else if err := copyExecutable(proof.Binary, dest); err != nil {
		return store.CronLock{}, err
	}
	digest, err := fileDigest(dest)
	if err != nil {
		return store.CronLock{}, fmt.Errorf("digest %s: %w", dest, err)
	}
	return store.CronLock{Ref: head, Binary: dest, Digest: digest}, nil
}

func (s *Service) pinnedBefore(ctx context.Context, id string) bool {
	sched, err := s.Schedules.GetCronSchedule(ctx, id)
	return err == nil && sched.LockedBinary != ""
}

func (s *Service) removePin(id string) error {
	if s.PinRoot == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(s.PinRoot, id))
}

func copyExecutable(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("read the compiled pipeline at %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()
	tmp, err := os.CreateTemp(filepath.Dir(dest), pinnedBinaryName+"-*")
	if err != nil {
		return fmt.Errorf("stage %s: %w", dest, err)
	}
	staged := tmp.Name()
	defer discardStaged(staged)
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("copy the compiled pipeline to %s: %w", staged, err)
	}
	if err := tmp.Chmod(0o700); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("make %s executable: %w", staged, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", staged, err)
	}
	if err := os.Rename(staged, dest); err != nil {
		return fmt.Errorf("publish %s: %w", dest, err)
	}
	return nil
}

func discardStaged(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		slog.Default().Warn("staged pipeline binary outlived its arm", "path", path, "error", err)
	}
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// safety: the next due instant is computed here so a freshly armed schedule reports one before the first tick.
func scheduleRow(d Declared, lock store.CronLock, armedBy string, now time.Time) (store.CronSchedule, error) {
	parsed, err := cronspec.Parse(d.Trigger.Cron)
	if err != nil {
		return store.CronSchedule{}, err
	}
	loc, err := d.Trigger.Location()
	if err != nil {
		return store.CronSchedule{}, err
	}
	catchUp, err := d.Trigger.CatchUpDuration()
	if err != nil {
		return store.CronSchedule{}, err
	}
	row := store.CronSchedule{
		ID:           d.ID(),
		RepoPath:     d.RepoPath,
		Pipeline:     d.Pipeline,
		Name:         d.Name,
		Cron:         d.Trigger.Cron,
		TZ:           d.Trigger.TZ,
		Overlap:      d.Trigger.OverlapPolicy(),
		CatchUp:      catchUp,
		Where:        d.Trigger.Where,
		Args:         d.Trigger.Args,
		LockedRef:    lock.Ref,
		LockedBinary: lock.Binary,
		LockedDigest: lock.Digest,
		ArmedAt:      now,
		ArmedBy:      armedBy,
	}
	if next := parsed.Next(now, loc); !next.IsZero() {
		row.NextDueAt = &next
	}
	return row, nil
}

func (s *Service) Disarm(ctx context.Context, id string) error {
	if _, err := s.Schedules.GetCronSchedule(ctx, id); err != nil {
		return err
	}
	if err := s.Schedules.DeleteCronSchedule(ctx, id); err != nil {
		return err
	}
	return s.removePin(id)
}

func (s *Service) Lock(ctx context.Context, id string, prove Prover) (_ store.CronSchedule, err error) {
	sched, err := s.Schedules.GetCronSchedule(ctx, id)
	if err != nil {
		return store.CronSchedule{}, err
	}
	if prove == nil {
		return store.CronSchedule{}, fmt.Errorf("%s: pinning needs to compile the pipeline, so it cannot be done without proof",
			DisplayName(sched))
	}
	proof, err := prove(ctx, sched.RepoPath, sched.Pipeline)
	if proof.Release != nil {
		defer func() { err = errors.Join(err, proof.Release()) }()
	}
	if err != nil {
		return store.CronSchedule{}, fmt.Errorf("%s: %w", DisplayName(sched), err)
	}
	lock, err := s.pin(sched.ID, readCheckout(ctx, sched.RepoPath).head, proof)
	if err != nil {
		return store.CronSchedule{}, fmt.Errorf("%s: %w", DisplayName(sched), err)
	}
	if err := s.Schedules.SetCronScheduleLock(ctx, sched.ID, lock); err != nil {
		return store.CronSchedule{}, err
	}
	return s.Schedules.GetCronSchedule(ctx, sched.ID)
}

func (s *Service) Unlock(ctx context.Context, id string) (store.CronSchedule, error) {
	sched, err := s.Schedules.GetCronSchedule(ctx, id)
	if err != nil {
		return store.CronSchedule{}, err
	}
	if err := s.Schedules.SetCronScheduleLock(ctx, sched.ID, store.CronLock{}); err != nil {
		return store.CronSchedule{}, err
	}
	if err := s.removePin(sched.ID); err != nil {
		return store.CronSchedule{}, err
	}
	return s.Schedules.GetCronSchedule(ctx, sched.ID)
}

type refreshReport struct {
	Repos     int      `json:"repos"`
	Updated   int      `json:"updated"`
	Withdrawn int      `json:"withdrawn"`
	Locked    int      `json:"locked"`
	Errors    []string `json:"errors,omitempty"`
}

// safety: the refresh runs every minute over every armed row, so an unchanged
// declaration must not write: an updated_at that moves each minute tells an
// operator nothing and costs a transaction per schedule.
func republished(stored, declared store.CronSchedule) bool {
	return stored.Declared &&
		stored.Cron == declared.Cron &&
		stored.TZ == declared.TZ &&
		stored.Overlap == declared.Overlap &&
		stored.CatchUp == declared.CatchUp &&
		stored.Where == declared.Where &&
		sameArgs(stored.Args, declared.Args)
}

func sameArgs(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (s *Service) refresh(ctx context.Context) (refreshReport, error) {
	stored, err := s.Schedules.ListCronSchedules(ctx)
	if err != nil {
		return refreshReport{}, err
	}
	byRepo := map[string][]store.CronSchedule{}
	var roots []string
	for _, sched := range stored {
		if _, seen := byRepo[sched.RepoPath]; !seen {
			roots = append(roots, sched.RepoPath)
		}
		byRepo[sched.RepoPath] = append(byRepo[sched.RepoPath], sched)
	}
	sort.Strings(roots)

	now := s.now()
	var report refreshReport
	for _, root := range roots {
		if pushedRepo(root) {
			report.Locked += len(byRepo[root])
			continue
		}
		report.Repos++
		declared, derr := s.declaredSchedules(root)
		if derr != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", root, derr))
			continue
		}
		byID := make(map[string]Declared, len(declared))
		for _, d := range declared {
			if d.local() {
				byID[d.ID()] = d
			}
		}
		for _, sched := range byRepo[root] {
			if sched.LockedBinary != "" || pushed(sched) {
				report.Locked++
				continue
			}
			s.refreshOne(ctx, sched, byID, now, &report)
		}
	}
	return report, nil
}

func (s *Service) refreshOne(
	ctx context.Context, sched store.CronSchedule, byID map[string]Declared,
	now time.Time, report *refreshReport,
) {
	if pushed(sched) || !s.evaluates(sched) {
		report.Locked++
		return
	}
	d, still := byID[sched.ID]
	if !still {
		if !sched.Declared {
			return
		}
		if err := s.Schedules.SetCronScheduleDeclared(ctx, sched.ID, false); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", DisplayName(sched), err))
			return
		}
		report.Withdrawn++
		return
	}
	lock := store.CronLock{Ref: sched.LockedRef, Binary: sched.LockedBinary, Digest: sched.LockedDigest}
	row, rerr := scheduleRow(d, lock, sched.ArmedBy, now)
	if rerr != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", DisplayName(sched), rerr))
		return
	}
	if republished(sched, row) {
		return
	}
	if _, _, err := s.Schedules.ArmCronSchedule(ctx, row); err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", DisplayName(sched), err))
		return
	}
	report.Updated++
}

func (s *Service) declaredSchedules(root string) ([]Declared, error) {
	declared, err := declaredSchedules(root)
	for i := range declared {
		declared[i].Team = s.team()
	}
	return declared, err
}

func releaseProofs(proofs map[string]Proof) (err error) {
	for _, proof := range proofs {
		if proof.Release != nil {
			err = errors.Join(err, proof.Release())
		}
	}
	return err
}
