package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// The team intake lock serializes selection with insertion. A replay returns
// before this point and any subsequent admission failure rolls back evictions.
func enforceRunConcurrencyTx(ctx context.Context, tx *storeTx, team Team, request IntakeRequest, admitted AdmissionResult, principal capability.Principal) error {
	input := admitted.Request.Request
	group := input.Concurrency
	if group == nil || input.Mode != runspec.IntakeExecute || request.Request.Lineage.RetryOf != "" || input.Lineage.ParentRunID != "" {
		return nil
	}
	if tx.scheduleAdmission != nil && tx.scheduleAdmission.schedule.LockedRef != "" {
		return ErrInvalidInput
	}
	ref := input.Git.Ref
	if branch, ok := runspec.OriginTrackingBranch(ref); ok && input.Source.FetchedFromRemote() && ref != group.Ref {
		ref = "refs/heads/" + branch
	}
	if tx.appAdmission != nil && input.PullRequest.Set {
		pr := input.PullRequest.Value
		if !pr.Fork && pr.HeadRepo == input.Git.Repository.Key && ref == "refs/pull/"+strconv.FormatInt(pr.Number, 10)+"/head" {
			ref = "refs/heads/" + pr.HeadRef
		}
	}
	if group.MaxActiveRuns <= 0 || group.Eviction != "fifo" || group.Ref == "" || len(group.Ref) > 1024 || strings.ContainsAny(group.Ref, "\x00\r\n") ||
		(ref != group.Ref && ref != "refs/heads/"+group.Ref) || runspec.ValidateRepoUse(group.Repository, runspec.RepoMachineStore) != nil {
		return ErrInvalidInput
	}
	source := input.Git.Repository
	if group.Repository != source.Key {
		checkout, err := runspec.CanonicalRepository(runspec.RepoInput{AbsolutePath: input.Source.Location.LocalCheckout})
		localPeer := principal.Class == capability.CredentialPeer && input.Origin == runspec.OriginLocal
		localSchedule := tx.scheduleAdmission != nil && tx.scheduleAdmission.authority() == principal.Authority &&
			tx.scheduleAdmission.schedule.Where == CronWhereLocal && tx.scheduleAdmission.schedule.RepoPath == input.Source.Location.LocalCheckout
		if err != nil || checkout.Key != source.Key || (!localPeer && !localSchedule) || input.Source.Location.RemoteURL != "" {
			return ErrInvalidInput
		}
	}
	if err := authorizeRunGroup(tx, principal, source, group.Repository); err != nil {
		return err
	}
	rows, err := tx.queryContext(ctx, `SELECT id FROM (
	SELECT id, ROW_NUMBER() OVER (ORDER BY number DESC) AS position FROM runs
	WHERE team=? AND concurrency_repository=? AND pipeline=? AND concurrency_ref=? AND concurrency_ref<>''
	  AND cancel_requested_at IS NULL AND finished_at IS NULL
) active WHERE position>=? ORDER BY id`, team, group.Repository, input.Pipeline, group.Ref, group.MaxActiveRuns)
	if err != nil {
		return err
	}
	var victims []runspec.RunID
	for rows.Next() {
		var id runspec.RunID
		if err := rows.Scan(&id); err != nil {
			return errors.Join(err, rows.Close())
		}
		victims = append(victims, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	// A reduced limit can evict several runs. Acquire all work locks before
	// any cancellation takes the shared billing ledger lock.
	if len(victims) > 1 {
		for _, id := range victims {
			if err := lockStateRunTx(ctx, tx, team, string(id)); err != nil {
				return err
			}
			if _, err := lockControllerCapacityTx(ctx, tx, team, string(id)); err != nil {
				return err
			}
		}
	}
	actor := runstate.Actor{Kind: runstate.ActorOperator, Authority: request.Authority}
	if tx.scheduleAdmission != nil || tx.appAdmission != nil {
		previous := tx.cancelingTeam
		tx.cancelingTeam = team
		defer func() { tx.cancelingTeam = previous }()
		actor = runstate.Actor{Kind: runstate.ActorOperator}
	}
	for _, id := range victims {
		_, err := applyRunTransitionTx(ctx, tx, team, runstate.RunTransition{
			RunID: id, To: runstate.RunCancelled, Cause: runstate.RunCancel,
			Actor:  actor,
			Reason: "replaced by " + admitted.RunID,
		}, reconcileCancellationNotice)
		var illegal *ErrIllegalTransition
		if err != nil && !(errors.As(err, &illegal) && illegal.Reason == ReasonTerminal) {
			return err
		}
	}
	tx.noteRunChange(team, admitted.RunID)
	_, err = tx.execContext(ctx, `UPDATE runs SET concurrency_repository=?,concurrency_ref=? WHERE team=? AND id=?`, group.Repository, group.Ref, team, admitted.RunID)
	return err
}

func authorizeRunGroup(tx *storeTx, p capability.Principal, source runspec.Repository, group runspec.RepoKey) error {
	// A verified delivery or schedule rechecks its repository consent in this
	// transaction. Its limit came from the controller's selected project config.
	if tx.appAdmission != nil && tx.appAdmission.authority() == p.Authority && group == source.Key ||
		tx.scheduleAdmission != nil && tx.scheduleAdmission.authority() == p.Authority {
		return nil
	}
	if !slices.Contains(p.Capability.Grants, capability.RunsControl) || p.Capability.Binding.Kind != capability.BindingNone {
		return holderRefusal()
	}
	if !capability.RepositoryAllowed(p.Capability.Repositories, capability.RepositoryIdentity{Key: string(source.Key), Display: source.Display}) {
		return holderRefusal()
	}
	if group != source.Key && !capability.RepositoryAllowed(p.Capability.Repositories, capability.RepositoryIdentity{Key: string(group)}) {
		return holderRefusal()
	}
	return nil
}
