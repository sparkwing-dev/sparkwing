package crons

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/cronspec"
	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

const scheduleIDPrefix = "crn_"

const scheduleIDHexLen = 12

func scheduleID(repoPath, pipeline, name string) string {
	return teamScheduleID(store.DefaultTeam, repoPath, pipeline, name)
}

func teamScheduleID(team store.Team, repoPath, pipeline, name string) string {
	seed := repoPath + "\x00" + pipeline
	if name != "" && name != store.CronScheduleDefaultName {
		seed += "\x00" + name
	}
	if team = store.NormalizeTeam(team); team != "" && team != store.DefaultTeam {
		seed = "team\x00" + string(team) + "\x00" + seed
	}
	sum := sha256.Sum256([]byte(seed))
	return scheduleIDPrefix + hex.EncodeToString(sum[:])[:scheduleIDHexLen]
}

func AppScheduleID(team store.Team, installationID, repositoryID int64, pipeline, name string) string {
	seed := "github-app-cron\x00" + string(store.NormalizeTeam(team)) + "\x00" +
		strconv.FormatInt(installationID, 10) + "\x00" + strconv.FormatInt(repositoryID, 10) + "\x00" + pipeline
	if name != "" && name != store.CronScheduleDefaultName {
		seed += "\x00" + name
	}
	sum := sha256.Sum256([]byte(seed))
	return scheduleIDPrefix + hex.EncodeToString(sum[:])[:scheduleIDHexLen]
}

func DisplayName(s store.CronSchedule) string {
	return displayName(s.RepoPath, s.Pipeline, s.Name)
}

func displayName(repoPath, pipeline, name string) string {
	base := repoLabel(repoPath) + "/" + pipeline
	if name == "" || name == store.CronScheduleDefaultName {
		return base
	}
	return base + "/" + name
}

func repoLabel(repoPath string) string {
	if !pushedRepo(repoPath) {
		return filepath.Base(repoPath)
	}
	trimmed := strings.TrimSuffix(strings.TrimRight(repoPath, "/"), ".git")
	if colon := strings.LastIndex(trimmed, ":"); colon >= 0 {
		if rest := trimmed[colon+1:]; !strings.HasPrefix(rest, "//") && strings.Contains(rest, "/") {
			trimmed = rest
		}
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 {
		return trimmed
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

func pushedRepo(repoPath string) bool {
	for _, scheme := range []string{"https://", "http://", "ssh://", "git://"} {
		if strings.HasPrefix(repoPath, scheme) {
			return true
		}
	}
	_, err := sourceurl.ValidateCloneURL(repoPath)
	return err == nil
}

func pushed(s store.CronSchedule) bool {
	return s.Where == store.CronWhereController || pushedRepo(s.RepoPath)
}

type Declared struct {
	RepoPath string
	Pipeline string
	Name     string
	Trigger  pipelines.ScheduleTrigger
	Team     store.Team
}

func (d Declared) ID() string { return teamScheduleID(d.Team, d.RepoPath, d.Pipeline, d.Name) }

func (d Declared) displayName() string { return displayName(d.RepoPath, d.Pipeline, d.Name) }

func (d Declared) local() bool { return d.Trigger.Where == pipelines.ScheduleWhereLocal }

func (d Declared) selector() string { return d.Pipeline + "/" + d.Name }

// declaredSchedules reads <repoRoot>/.sparkwing/sparkwing.yaml and returns one
// entry per declared cadence, in declaration order. A readable config that
// declares no cadence yields no schedules and no error; the config's own
// validation rejects a malformed cron before it gets here.
//
// A checkout that is gone, or a config that cannot be read, is an error rather
// than an empty answer. The two are indistinguishable to a caller that only
// counts schedules, and reading the second as the first silently disarms
// everything the host had armed.
func declaredSchedules(repoRoot string) ([]Declared, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", repoRoot, err)
	}
	if _, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("read the checkout at %s: %w", root, err)
	}
	path := filepath.Join(root, ".sparkwing", projectconfig.Filename)
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	cfg, err := projectconfig.Load(path)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("read %s: it went away while it was being read", path)
	}
	var out []Declared
	for _, p := range cfg.Registry().Pipelines {
		for i := range p.On.Schedule {
			entry := p.On.Schedule[i]
			out = append(out, Declared{
				RepoPath: root,
				Pipeline: p.Name,
				Name:     entry.EffectiveName(),
				Trigger:  entry,
			})
		}
	}
	return out, nil
}

type Launcher interface {
	Launch(ctx context.Context, s store.CronSchedule, due time.Time) (runID string, err error)

	// Active reports whether the run is still pending or running as stored.
	// A run that has sat unclaimed for longer than staleAfter is not active
	// either: nothing is going to pick it up, and an overlap policy of skip would otherwise wedge the schedule for good.
	// sched is the schedule that fired the run, whose team owns it.
	Active(ctx context.Context, sched store.CronSchedule, runID string, staleAfter time.Duration) (bool, error)
}

type ScheduleStore interface {
	ArmCronSchedule(ctx context.Context, sched store.CronSchedule) (store.CronSchedule, bool, error)
	ListCronSchedules(ctx context.Context) ([]store.CronSchedule, error)
	GetCronSchedule(ctx context.Context, id string) (store.CronSchedule, error)
	SetCronScheduleDeclared(ctx context.Context, id string, declared bool) error
	SetCronScheduleNextDue(ctx context.Context, id string, next *time.Time) error
	SetCronScheduleLock(ctx context.Context, id string, lock store.CronLock) error
	SetCronOverride(ctx context.Context, id string, o store.CronOverride) error
	DeleteCronSchedule(ctx context.Context, id string) error
	ResolveCronDue(ctx context.Context, id string, cursor time.Time, next *time.Time, fire *store.CronFire) error
	ListCronFires(ctx context.Context, scheduleID string, limit int) ([]store.CronFire, error)
}

// Service evaluates schedules against one home's runs store.
//
// Set LockPath before [Service.Tick] on a host whose timer calls it: the tick
// takes an exclusive lock on that file so two timers, or a timer and a hand-run
// tick, cannot resolve the same due instant twice. Leave it empty in a caller
// that already holds exclusion of its own, such as the store's one active
// controller ticking through [store.Operator.RunCronTick].
type Service struct {
	Operator *store.Operator
	Launcher Launcher

	Schedules ScheduleStore

	Now func() time.Time

	Host    string
	Version string

	LockPath string

	PinRoot string

	ArmedBy string

	Side string

	NativeTimer *crontimer.Host
}

func (s *Service) evaluates(sched store.CronSchedule) bool {
	return sideOrLocal(sched.Where) == sideOrLocal(s.Side)
}

func sideOrLocal(where string) string {
	if where == "" {
		return store.CronWhereLocal
	}
	return where
}

func (s *Service) team() store.Team {
	if t, ok := s.Schedules.(interface{ Team() store.Team }); ok {
		return t.Team()
	}
	return store.DefaultTeam
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

const (
	stateArmed      = "armed"
	statePaused     = "paused"
	stateUndeclared = "undeclared"
)

const (
	lockFollows = "follows"
	lockPinned  = "pinned"
	lockAhead   = "ahead"
	lockDirty   = "dirty"
	lockMissing = "missing"
)

const shortRefLen = 7

type Lock struct {
	Ref    string `json:"ref,omitempty"`
	Binary string `json:"binary,omitempty"`
	Digest string `json:"digest,omitempty"`
	State  string `json:"state"`
}

func (l Lock) shortRef() string {
	if len(l.Ref) <= shortRefLen {
		return l.Ref
	}
	return l.Ref[:shortRefLen]
}

type Row struct {
	store.CronSchedule
	Display        string                `json:"name"`
	ScheduleName   string                `json:"schedule_name"`
	State          string                `json:"state"`
	StateDetail    string                `json:"state_detail,omitempty"`
	Lock           Lock                  `json:"lock"`
	Effective      store.CronDeclaration `json:"effective"`
	OverrideFields []string              `json:"override_fields,omitempty"`
	OverrideStale  bool                  `json:"override_stale,omitempty"`
	Location       *time.Location        `json:"-"`
}

func newRow(ctx context.Context, s store.CronSchedule, ck checkouts) Row {
	loc, err := trigger(s).Location()
	if err != nil {
		loc = time.UTC
	}
	lock := lockOf(ctx, s, ck)
	eff := s.Effective()
	eff.CatchUp = clampCatchUp(eff.CatchUp)
	return Row{
		CronSchedule:   s,
		Display:        DisplayName(s),
		ScheduleName:   scheduleEntryName(s),
		State:          stateOf(s),
		StateDetail:    stateDetail(s, lock),
		Lock:           lock,
		Effective:      eff,
		OverrideFields: overrideFields(s),
		OverrideStale:  overrideStale(s),
		Location:       loc,
	}
}

func stateOf(s store.CronSchedule) string {
	switch {
	case !s.Declared:
		return stateUndeclared
	case s.Paused:
		return statePaused
	default:
		return stateArmed
	}
}

func scheduleEntryName(s store.CronSchedule) string {
	if s.Name == "" {
		return store.CronScheduleDefaultName
	}
	return s.Name
}

func lockOf(ctx context.Context, s store.CronSchedule, ck checkouts) Lock {
	lock := Lock{Ref: s.LockedRef, Binary: s.LockedBinary, Digest: s.LockedDigest, State: lockFollows}
	if pushed(s) {
		if s.LockedRef != "" {
			lock.State = lockPinned
		}
		return lock
	}
	if s.LockedBinary == "" {
		return lock
	}
	lock.State = lockPinned
	if _, err := os.Stat(s.LockedBinary); err != nil {
		lock.State = lockMissing
		return lock
	}
	if ck == nil || s.LockedRef == "" {
		return lock
	}
	state := ck.at(ctx, s.RepoPath)
	switch {
	case state.head != "" && state.head != s.LockedRef:
		lock.State = lockAhead
	case state.dirty:
		lock.State = lockDirty
	}
	return lock
}

func stateDetail(s store.CronSchedule, l Lock) string {
	if !pushed(s) {
		return lockDetail(l)
	}
	if l.Ref == "" {
		return "branch tip"
	}
	return "pinned " + l.shortRef()
}

func lockDetail(l Lock) string {
	switch l.State {
	case lockPinned:
		return "locked " + l.shortRef()
	case lockAhead:
		return "locked, checkout ahead"
	case lockDirty:
		return "locked, checkout dirty"
	case lockMissing:
		return "locked, binary missing"
	}
	return ""
}

func trigger(s store.CronSchedule) *pipelines.ScheduleTrigger {
	eff := s.Effective()
	where := eff.Where
	if where == "" {
		where = pipelines.ScheduleWhereLocal
	}
	return &pipelines.ScheduleTrigger{
		Name:    scheduleEntryName(s),
		Cron:    eff.Cron,
		Where:   where,
		TZ:      eff.TZ,
		Overlap: eff.Overlap,
		Args:    eff.Args,
	}
}

type evaluable struct {
	schedule   *cronspec.Schedule
	loc        *time.Location
	catchUp    time.Duration
	staleAfter time.Duration
	args       map[string]string
}

func prepare(s store.CronSchedule) (evaluable, error) {
	t := trigger(s)
	// safety: an override is typed by hand after the config was validated, so
	// the effective cadence goes through the config's own validator here.
	if err := t.Validate(s.Pipeline); err != nil {
		return evaluable{}, err
	}
	parsed, err := cronspec.Parse(t.Cron)
	if err != nil {
		return evaluable{}, err
	}
	loc, err := t.Location()
	if err != nil {
		return evaluable{}, err
	}
	catchUp := clampCatchUp(s.Effective().CatchUp)
	// safety: a zero window takes the default here, because zero would launch
	// over a run still waiting for a runner.
	staleAfter := cmp.Or(catchUp, pipelines.DefaultScheduleCatchUp)
	return evaluable{schedule: parsed, loc: loc, catchUp: catchUp, staleAfter: staleAfter, args: t.Args}, nil
}

func clampCatchUp(d time.Duration) time.Duration {
	if d == 0 {
		return 0
	}
	return min(max(d, limits.ScheduleCatchUpMin), limits.ScheduleCatchUpMax)
}

func (e evaluable) nextAfter(at time.Time) *time.Time {
	next := e.schedule.Next(at, e.loc)
	if next.IsZero() {
		return nil
	}
	return &next
}

type checkouts map[string]checkoutState

type checkoutState struct {
	head  string
	dirty bool
}

func newCheckouts() checkouts { return checkouts{} }

func (c checkouts) at(ctx context.Context, root string) checkoutState {
	if state, seen := c[root]; seen {
		return state
	}
	state := readCheckout(ctx, root)
	c[root] = state
	return state
}

func readCheckout(ctx context.Context, root string) checkoutState {
	var state checkoutState
	ctx, cancel := context.WithTimeout(ctx, checkoutReadTimeout)
	defer cancel()
	head, err := procenv.HostCommandContext(ctx, "git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return state
	}
	state.head = strings.TrimSpace(string(head))
	status, err := procenv.HostCommandContext(ctx, "git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		return state
	}
	state.dirty = strings.TrimSpace(string(status)) != ""
	return state
}

const checkoutReadTimeout = 10 * time.Second

func (s *Service) List(ctx context.Context) ([]Row, error) {
	stored, err := s.Schedules.ListCronSchedules(ctx)
	if err != nil {
		return nil, err
	}
	ck := newCheckouts()
	out := make([]Row, 0, len(stored))
	for _, sched := range stored {
		out = append(out, newRow(ctx, sched, ck))
	}
	return out, nil
}

func (s *Service) Show(ctx context.Context, id string, fires int) (Row, []store.CronFire, error) {
	sched, err := s.Schedules.GetCronSchedule(ctx, id)
	if err != nil {
		return Row{}, nil, err
	}
	history, err := s.Schedules.ListCronFires(ctx, id, fires)
	if err != nil {
		return Row{}, nil, err
	}
	return newRow(ctx, sched, newCheckouts()), history, nil
}

func (s *Service) Upcoming(ctx context.Context, id string, n int) ([]time.Time, error) {
	sched, err := s.Schedules.GetCronSchedule(ctx, id)
	if err != nil {
		return nil, err
	}
	eval, err := prepare(sched)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", DisplayName(sched), err)
	}
	return eval.schedule.Upcoming(s.now(), eval.loc, n), nil
}

var errAmbiguousName = errors.New("more than one schedule carries that name")

func (s *Service) Resolve(ctx context.Context, name string) (store.CronSchedule, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return store.CronSchedule{}, errors.New("crons: a schedule name is required")
	}
	if strings.HasPrefix(trimmed, scheduleIDPrefix) {
		return s.Schedules.GetCronSchedule(ctx, trimmed)
	}
	stored, err := s.Schedules.ListCronSchedules(ctx)
	if err != nil {
		return store.CronSchedule{}, err
	}
	var byDisplay, bySelector, byPipeline []store.CronSchedule
	for _, sched := range stored {
		switch {
		case DisplayName(sched) == trimmed:
			byDisplay = append(byDisplay, sched)
		case sched.Pipeline+"/"+scheduleEntryName(sched) == trimmed:
			bySelector = append(bySelector, sched)
		case sched.Pipeline == trimmed:
			byPipeline = append(byPipeline, sched)
		}
	}
	for _, candidates := range [][]store.CronSchedule{byDisplay, bySelector, byPipeline} {
		switch len(candidates) {
		case 0:
			continue
		case 1:
			return candidates[0], nil
		}
		names := make([]string, 0, len(candidates))
		for _, c := range candidates {
			names = append(names, DisplayName(c))
		}
		sort.Strings(names)
		return store.CronSchedule{}, fmt.Errorf("crons: %q: %w: %s",
			trimmed, errAmbiguousName, strings.Join(names, ", "))
	}
	return store.CronSchedule{}, fmt.Errorf(
		"crons: no schedule named %q is armed here; `sparkwing schedules list` names them: %w", trimmed, store.ErrNotFound,
	)
}

func overrideFields(s store.CronSchedule) []string {
	if s.Override == nil {
		return nil
	}
	var out []string
	if s.Override.Cron != "" {
		out = append(out, "cron")
	}
	if s.Override.TZSet || s.Override.TZ != "" {
		out = append(out, "tz")
	}
	if s.Override.Overlap != "" {
		out = append(out, "overlap")
	}
	if s.Override.CatchUp != nil {
		out = append(out, "catch_up")
	}
	if s.Override.Args != nil {
		out = append(out, "args")
	}
	return out
}

func overrideStale(s store.CronSchedule) bool {
	if s.Override == nil {
		return false
	}
	base, now := s.Override.Base, s.Declaration()
	return base.Cron != now.Cron ||
		base.TZ != now.TZ ||
		base.Overlap != now.Overlap ||
		base.CatchUp != now.CatchUp ||
		base.Where != now.Where ||
		!maps.Equal(base.Args, now.Args)
}

func (s *Service) pinnedBinaryReady(sched store.CronSchedule) error {
	if sched.LockedBinary == "" {
		return nil
	}
	if _, err := os.Stat(sched.LockedBinary); err != nil {
		return fmt.Errorf(
			"the pinned pipeline binary at %s is gone; re-run `sparkwing schedules install` to pin the checkout again, "+
				"or `sparkwing schedules set --schedule %s --unpin` to follow it", sched.LockedBinary, DisplayName(sched),
		)
	}
	return nil
}
