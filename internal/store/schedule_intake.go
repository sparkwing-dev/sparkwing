package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type scheduleAdmission struct {
	schedule CronSchedule
	due      time.Time
	consent  string
	caller   *capability.Authorized
}

func (in scheduleAdmission) lock(ctx context.Context, tx *storeTx) error {
	var authorities []capability.AuthorityRef
	if in.caller != nil {
		authorities = append(authorities, in.caller.Principal.Authority)
	}
	if in.consent != "" {
		var saved scheduleConsent
		if json.Unmarshal([]byte(in.consent), &saved) != nil || saved.Version != 1 {
			return bindingRefusal()
		}
		authorities = append(authorities, saved.Authority)
	}
	return acquireLockSet(ctx, tx, func() lockSet {
		set := discoverAuthorityLocks(ctx, tx, authorities)
		set.add(lockTeam, true, string(in.schedule.Team))
		if in.schedule.GitHubInstallationID > 0 {
			set = tx.operator.discoverInstallationLocks(ctx, tx, set, in.schedule.GitHubInstallationID)
		}
		return set
	})
}

func (in scheduleAdmission) authority() capability.AuthorityRef {
	return capability.AuthorityRef{Kind: "schedule", ID: in.schedule.ID}
}

// AdmitScheduledRun admits a persisted schedule through the shared sealed intake.
func (t *Tenant) AdmitScheduledRun(ctx context.Context, schedule CronSchedule, due time.Time) (AdmissionResult, error) {
	if due.IsZero() {
		return AdmissionResult{}, ErrInvalidInput
	}
	return t.admitSchedule(ctx, schedule, schedule.ID+"@"+due.UTC().Format(time.RFC3339Nano), due, nil)
}

func scheduleDisplay(schedule CronSchedule) (string, error) {
	if schedule.GitHubRepositoryID == 0 {
		return schedule.RepoPath, nil
	}
	remote, err := sourceurl.ValidateCloneURL(schedule.RepoPath)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(remote)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return "", fmt.Errorf("%w: App schedule repository is not a GitHub URL", ErrInvalidInput)
	}
	repo, ok := ParseGitHubRepo(strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git"))
	if !ok {
		return "", fmt.Errorf("%w: App schedule repository must name owner/name", ErrInvalidInput)
	}
	return repo.Slug(), nil
}

func (t *Tenant) admitSchedule(ctx context.Context, schedule CronSchedule, key string, due time.Time, caller *capability.Authorized) (AdmissionResult, error) {
	if schedule.Team != t.team || schedule.Where != CronWhereController && schedule.Where != CronWhereLocal {
		return AdmissionResult{}, ErrInvalidInput
	}
	in := scheduleAdmission{schedule: schedule, due: due, caller: caller}
	var saved scheduleConsent
	if err := t.s.queryRow(ctx, `SELECT consent_json FROM cron_schedules WHERE team=? AND id=?`, t.team, schedule.ID).Scan(&in.consent); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AdmissionResult{}, notFound("schedule", schedule.ID)
		}
		return AdmissionResult{}, err
	}
	plainConsent, err := decodeScheduleDocument(t.s, t.team, schedule.ID, "consent_json", []byte(in.consent))
	if err != nil {
		return AdmissionResult{}, err
	}
	in.consent = string(plainConsent)
	display, err := scheduleDisplay(schedule)
	if err != nil {
		return AdmissionResult{}, err
	}
	input := runspec.Request{
		Version: 1, Team: string(t.team), Pipeline: schedule.Pipeline, Mode: runspec.IntakeExecute, Origin: runspec.OriginSchedule,
		RequestedArgs: schedule.Effective().Args, Git: runspec.Git{Repository: runspec.Repository{Key: schedule.RepositoryKey, Display: display}, Ref: schedule.GitBranch, SHA: schedule.LockedRef},
	}
	if in.consent != "" {
		if json.Unmarshal([]byte(in.consent), &saved) != nil || saved.Version != 1 {
			return AdmissionResult{}, bindingRefusal()
		}
		input = saved.Request
		input.Dispatch = ""
	} else {
		remote, err := sourceurl.ValidateCloneURL(schedule.RepoPath)
		if err != nil {
			return AdmissionResult{}, err
		}
		input.Source.Location = runspec.SourceLocation{RemoteURL: remote, PipelineDir: ".sparkwing"}
	}
	input.Team, input.Pipeline, input.Origin = string(t.team), schedule.Pipeline, runspec.OriginSchedule
	input.RequestedArgs = schedule.Effective().Args
	// safety: only fire-time lookup may name the default branch; an armed request cannot carry one in.
	input.Git.DefaultBranch, input.Git.RepositoryName = runspec.Optional[string]{}, runspec.Optional[string]{}
	// safety: replays identify persisted intent because source facts can change after admission.
	intent := input
	var replay AdmissionResult
	err = t.s.inTx(ctx, func(tx *storeTx) error {
		if err := in.lock(ctx, tx); err != nil {
			return err
		}
		tx.scheduleAdmission = &in
		if !schedule.Declared || caller == nil && schedule.Paused {
			return bindingRefusal()
		}
		p, err := in.resolve(ctx, tx)
		if err != nil {
			return err
		}
		scope, err := intakeScope(p, schedule.Pipeline)
		if err != nil {
			return err
		}
		digest, err := intakeDigest(IntakeRequest{Request: intent}, admittedSnapshot{})
		if err != nil {
			return err
		}
		replay, _, err = replayAdmissionTx(ctx, tx, t.team, scope, key, string(digest), p)
		return err
	})
	if err != nil || replay.Replayed {
		return replay, err
	}
	policy, ok := t.s.intakePolicy.(ScheduleSourcePolicy)
	if !ok {
		return AdmissionResult{}, authorityError(hosterr.Unavailable, "schedule source resolver is unavailable")
	}
	input, err = policy.ResolveScheduleSource(ctx, schedule, input)
	if err != nil {
		return AdmissionResult{}, err
	}

	input.Team, input.Pipeline, input.Origin = string(t.team), schedule.Pipeline, runspec.OriginSchedule
	input.RequestedArgs = schedule.Effective().Args
	// safety: the controller's source policy reads an App schedule's default-branch placement at fire time; it
	// travels only on the server-side intake request.
	placement := input.Placement
	input.Placement = nil
	request := IntakeRequest{Authority: in.authority(), IdempotencyKey: key, Request: input, SourceCredentialVerified: input.SourceCredentialVerified, UnverifiedReason: input.SourceUnverifiedReason, Intent: &intent, RepositoryPlacement: placement}
	request.Request.SourceCredentialVerified = false
	request.Request.SourceUnverifiedReason = ""
	var result AdmissionResult
	err = t.s.inTx(ctx, func(tx *storeTx) error {
		if err := in.lock(ctx, tx); err != nil {
			return err
		}
		tx.scheduleAdmission = &in
		if !schedule.Declared || caller == nil && schedule.Paused {
			return bindingRefusal()
		}
		var err error
		result, err = admitRun(ctx, tx, t.team, request, tx.now(ctx))
		if err != nil {
			return err
		}
		if _, err = in.resolve(ctx, tx); err != nil {
			return err
		}
		if result.Replayed {
			return nil
		}
		cursor, next := schedule.CursorAt, schedule.NextDueAt
		fire := &CronFire{DueAt: due, DecidedAt: tx.now(ctx), Outcome: CronOutcomeFired, RunID: result.RunID, Args: input.RequestedArgs}
		if due.IsZero() {
			fire.DueAt, fire.Detail = tx.now(ctx), "run now"
		} else {
			if in.consent != "" {
				expected, err := scheduleNext(schedule, due.Add(-time.Nanosecond), 0)
				if err != nil {
					return err
				}
				if due.After(tx.now(ctx)) || !due.After(schedule.CursorAt) || expected == nil || !expected.Equal(due) {
					return authorityError(apierr.Conflict, "schedule instant is not due")
				}
			}
			cursor = due
			next, err = scheduleNext(schedule, tx.now(ctx), 0)
			if err != nil {
				return err
			}
		}
		return t.resolveCronDueTx(ctx, tx, schedule.ID, cursor, next, fire, tx.now(ctx))
	})
	if err != nil {
		return AdmissionResult{}, err
	}
	return result, nil
}

func (in scheduleAdmission) resolve(ctx context.Context, tx *storeTx) (capability.Principal, error) {
	if err := checkRestoreScheduleTx(ctx, tx, in.due); err != nil {
		return capability.Principal{}, err
	}
	s := in.schedule
	if in.consent == "" && s.GitHubInstallationID <= 0 {
		return capability.Principal{}, bindingRefusal()
	}
	tenant := &Tenant{s: tx.store, team: s.Team}
	if in.caller != nil {
		if in.caller.Target.Team != string(s.Team) {
			return capability.Principal{}, bindingRefusal()
		}
		if _, err := tenant.scheduleAuthorityTx(ctx, tx, in.caller.Principal.Authority); err != nil {
			return capability.Principal{}, err
		}
	}
	if in.consent != "" {
		var saved scheduleConsent
		if json.Unmarshal([]byte(in.consent), &saved) != nil || saved.Version != 1 {
			return capability.Principal{}, bindingRefusal()
		}
		if _, err := tenant.scheduleAuthorityTx(ctx, tx, saved.Authority); err != nil {
			return capability.Principal{}, err
		}
	}
	if s.GitHubInstallationID > 0 {
		if err := tenant.checkGitHubAppScheduleTx(ctx, tx, s.GitHubInstallationID, s.GitHubRepositoryID); err != nil {
			return capability.Principal{}, err
		}
	}
	current, err := scanCronSchedule(tx.store, tx.QueryRowContext(ctx, `SELECT `+cronScheduleColumns+` FROM cron_schedules WHERE team=? AND id=? AND NOT EXISTS (SELECT 1 FROM team_deletions WHERE slug=?)`+tx.forUpdate(), s.Team, s.ID, s.Team).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return capability.Principal{}, notFound("schedule", s.ID)
	}
	if err != nil {
		return capability.Principal{}, err
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT consent_json FROM cron_schedules WHERE team=? AND id=?`, s.Team, s.ID).Scan(&raw); err != nil {
		return capability.Principal{}, err
	}
	plainConsent, err := decodeScheduleDocument(tx.store, s.Team, s.ID, "consent_json", []byte(raw))
	if err != nil {
		return capability.Principal{}, err
	}
	raw = string(plainConsent)
	if raw != in.consent {
		return capability.Principal{}, bindingRefusal()
	}
	if current.RepoPath != s.RepoPath || current.RepositoryKey != s.RepositoryKey || current.Pipeline != s.Pipeline || current.GitBranch != s.GitBranch || current.LockedRef != s.LockedRef || current.Where != s.Where || current.GitHubInstallationID != s.GitHubInstallationID || current.GitHubRepositoryID != s.GitHubRepositoryID || !current.ArmedAt.Equal(s.ArmedAt) || current.ArmedBy != s.ArmedBy || current.Paused != s.Paused || current.Declared != s.Declared || !reflect.DeepEqual(current.Effective(), s.Effective()) {
		return capability.Principal{}, authorityError(hosterr.Forbidden, "schedule declaration changed before admission")
	}
	// safety: a fire acts for the armer; run now acts for the member who pressed it.
	subject := capability.Subject{Kind: capability.SubjectService, ID: s.ArmedBy}
	if in.caller != nil {
		subject = in.caller.Principal.Capability.Subject
	}
	return capability.Principal{Authority: in.authority(), Capability: capability.Capability{Team: string(s.Team), Audience: capability.Controller, Subject: subject, Grants: []capability.Grant{capability.RunsWrite}, Binding: capability.Binding{Kind: capability.BindingNone}}}, nil
}

// VerifiedScheduleIntake returns source facts only from the locked schedule admission transaction.
func VerifiedScheduleIntake(ctx context.Context, resolver capability.AuthorityResolver, request IntakeRequest) (runspec.SourceLocation, error) {
	tx, ok := resolver.(*storeTx)
	if !ok || tx.scheduleAdmission == nil || tx.scheduleAdmission.authority() != request.Authority {
		return runspec.SourceLocation{}, authorityError(hosterr.Forbidden, "verified schedule origin is unavailable")
	}
	if _, err := tx.scheduleAdmission.resolve(ctx, tx); err != nil {
		return runspec.SourceLocation{}, err
	}
	return request.Request.Source.Location, nil
}
