package crons

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/cronspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type Prover func(ctx context.Context, repoRoot, pipeline string) (release func() error, err error)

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
		var herr error
		if head, herr = pinCommit(ctx, root); herr != nil {
			if err := s.keepPins(ctx, locals, herr); err != nil {
				return ArmReport{}, err
			}
		}
	}

	now := s.now()
	var prepared []store.CronSchedule
	for _, d := range locals {
		lock := store.CronLock{}
		if _, pinned := proofs[d.Pipeline]; pinned && !opts.Follow {
			lock = store.CronLock{Ref: head}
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
		stored, created, aerr := s.Schedules.ArmCronSchedule(ctx, row)
		if aerr != nil {
			return report, aerr
		}
		if perr := s.removePin(d.ID()); perr != nil {
			return report, fmt.Errorf("%s: %w", d.displayName(), perr)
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

func (s *Service) proveAll(ctx context.Context, root string, locals []Declared, prove Prover) (map[string]func() error, error) {
	if prove == nil {
		return nil, nil
	}
	proofs := map[string]func() error{}
	for _, d := range locals {
		if _, done := proofs[d.Pipeline]; done {
			continue
		}
		release, err := prove(ctx, root, d.Pipeline)
		if err != nil {
			if release != nil {
				err = errors.Join(err, release())
			}
			err = errors.Join(err, releaseProofs(proofs))
			return nil, fmt.Errorf("%s does not compile, so nothing in %s was armed: %w",
				d.Pipeline, root, err)
		}
		proofs[d.Pipeline] = release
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

func (s *Service) removePin(id string) error {
	if s.PinRoot == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(s.PinRoot, id))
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
		ID:        d.ID(),
		RepoPath:  d.RepoPath,
		Pipeline:  d.Pipeline,
		Name:      d.Name,
		Cron:      d.Trigger.Cron,
		TZ:        d.Trigger.TZ,
		Overlap:   d.Trigger.OverlapPolicy(),
		CatchUp:   catchUp,
		Where:     d.Trigger.Where,
		Args:      d.Trigger.Args,
		LockedRef: lock.Ref,
		ArmedAt:   now,
		ArmedBy:   armedBy,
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
	release, err := prove(ctx, sched.RepoPath, sched.Pipeline)
	if release != nil {
		defer func() { err = errors.Join(err, release()) }()
	}
	if err != nil {
		return store.CronSchedule{}, fmt.Errorf("%s: %w", DisplayName(sched), err)
	}
	head, err := pinCommit(ctx, sched.RepoPath)
	if err != nil {
		return store.CronSchedule{}, cannotPin(DisplayName(sched), err)
	}
	lock := store.CronLock{Ref: head}
	if err := s.Schedules.SetCronScheduleLock(ctx, sched.ID, lock); err != nil {
		return store.CronSchedule{}, err
	}
	return s.Schedules.GetCronSchedule(ctx, sched.ID)
}

func pinCommit(ctx context.Context, root string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkoutReadTimeout)
	defer cancel()
	head, err := readHead(ctx, root)
	if err != nil {
		return "", fmt.Errorf("no commit can be read from %s: %w", root, err)
	}
	return head, nil
}

func cannotPin(schedule string, cause error) error {
	return &apierr.Error{Code: apierr.Conflict, Message: fmt.Sprintf("%s: cannot pin, %v", schedule, cause)}
}

func (s *Service) keepPins(ctx context.Context, locals []Declared, cause error) error {
	stored, err := s.Schedules.ListCronSchedules(ctx)
	if err != nil {
		return err
	}
	for _, sched := range stored {
		if sched.LockedRef != "" && slices.ContainsFunc(locals, func(d Declared) bool { return d.ID() == sched.ID }) {
			return cannotPin(DisplayName(sched), cause)
		}
	}
	return nil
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
			if sched.LockedRef != "" || pushed(sched) {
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
	row, rerr := scheduleRow(d, store.CronLock{}, sched.ArmedBy, now)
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

func releaseProofs(proofs map[string]func() error) (err error) {
	for _, release := range proofs {
		if release != nil {
			err = errors.Join(err, release())
		}
	}
	return err
}
