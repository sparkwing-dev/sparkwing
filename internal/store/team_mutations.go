package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func (t *Tenant) teamMutationTx(ctx context.Context, a capability.Authorized, operation, subject string, write func(*storeTx, capability.Principal) error) error {
	return t.s.inTx(ctx, func(tx *storeTx) error {
		return t.teamMutationInTx(ctx, tx, a, operation, subject, write)
	})
}

func (t *Tenant) teamMutationInTx(ctx context.Context, tx *storeTx, a capability.Authorized, operation, subject string, write func(*storeTx, capability.Principal) error) error {
	if a.Target.RunID != "" || a.Target.NodeID != "" || a.ResultReplay || a.LogTailAttempt != 0 {
		return bindingRefusal()
	}
	if err := acquireLockSet(ctx, tx, func() lockSet {
		set := discoverAuthorityLocks(ctx, tx, []capability.AuthorityRef{a.Principal.Authority})
		set.add(lockTeam, true, string(t.team))
		return set
	}); err != nil {
		return err
	}
	if err := t.credentialAdminTx(ctx, tx, a); err != nil {
		return err
	}
	p, err := resolveTeamAuthorityTx(ctx, tx, t.team, a.Principal.Authority, sameTeam)
	if err != nil {
		return err
	}
	if err := write(tx, p); err != nil {
		return err
	}
	if err := t.credentialAdminTx(ctx, tx, a); err != nil {
		return err
	}
	return recordMutationAuditTx(ctx, tx, t.team, auditPrincipalActor(p), operation, subject)
}

func recordMutationAuditTx(ctx context.Context, tx *storeTx, team Team, actor auditActor, operation, subject string) error {
	return tx.operator.recordAudit(ctx, tx, auditContext{At: tx.now(ctx), Team: team, Actor: actor}, auditMutation{SubjectID: subject, Operation: auditOperation(operation)})
}

// RenameAuthorizedTeam changes the display name under current team administration.
func (t *Tenant) RenameAuthorizedTeam(ctx context.Context, a capability.Authorized, name string) (TeamInfo, error) {
	var out TeamInfo
	err := t.teamMutationTx(ctx, a, "RenameAuthorizedTeam", string(t.team), func(tx *storeTx, _ capability.Principal) error {
		name = strings.TrimSpace(name)
		if name == "" || len(name) > maxDisplayNameLen {
			return fmt.Errorf("%w: a display name is 1 to %d characters", ErrInvalidInput, maxDisplayNameLen)
		}
		if _, err := tx.execContext(ctx, `UPDATE teams SET display_name=?,updated_at=? WHERE name=?`, name, tx.now(ctx).UnixNano(), t.team); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT name,display_name,created_by FROM teams WHERE name=?`, t.team).Scan(&out.Slug, &out.DisplayName, &out.CreatedBy)
	})
	if err != nil {
		return TeamInfo{}, err
	}
	return out, nil
}

// CreateAuthorizedInvitation creates or replays an invitation under current administration.
func (t *Tenant) CreateAuthorizedInvitation(ctx context.Context, a capability.Authorized, email string, role Role, key string) (Invitation, error) {
	var out Invitation
	identity, err := json.Marshal([]string{string(t.team), a.Principal.Capability.Subject.ID, key})
	if err != nil {
		return Invitation{}, err
	}
	sum := sha256.Sum256(identity)
	id := hex.EncodeToString(sum[:])
	err = t.teamMutationTx(ctx, a, "CreateAuthorizedInvitation", id, func(tx *storeTx, p capability.Principal) error {
		if p.Capability.Subject != a.Principal.Capability.Subject {
			return bindingRefusal()
		}
		email = normalizeEmail(email)
		if !looksLikeEmail(email) || !plainEmailAddress(email) {
			return ErrInvitationAddress
		}
		if !role.Valid() || strings.TrimSpace(key) == "" {
			return ErrInvalidInput
		}
		var created, expires int64
		err := tx.QueryRowContext(ctx, `SELECT id,team,email,role,invited_by,created_at,expires_at FROM invitations WHERE team=? AND id=?`, t.team, id).Scan(&out.ID, &out.Team, &out.Email, &out.Role, &out.InvitedBy, &created, &expires)
		if err == nil {
			if out.Email != email || out.Role != role {
				return authorityError(apierr.Conflict, "idempotency key names another invitation")
			}
			out.CreatedAt, out.ExpiresAt = time.Unix(0, created).UTC(), time.Unix(0, expires).UTC()
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		} else {
			out, err = t.createInvitationTx(ctx, tx, p.Capability.Subject.ID, email, role, id, tx.now(ctx))
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Invitation{}, err
	}
	return out, nil
}

// DeleteAuthorizedInvitation withdraws an open invitation under current administration.
func (t *Tenant) DeleteAuthorizedInvitation(ctx context.Context, a capability.Authorized, id string) error {
	return t.teamMutationTx(ctx, a, "DeleteAuthorizedInvitation", id, func(tx *storeTx, _ capability.Principal) error {
		result, err := tx.execContext(ctx, `UPDATE invitations SET withdrawn_at=? WHERE team=? AND id=? AND accepted_at IS NULL AND withdrawn_at IS NULL`, tx.now(ctx).UnixNano(), t.team, id)
		return credentialRowChanged(result, err)
	})
}

// DeleteAuthorizedTeam closes the current owner's team after its deletion guards pass.
func (t *Tenant) DeleteAuthorizedTeam(ctx context.Context, a capability.Authorized) (TeamDeletion, error) {
	var out TeamDeletion
	err := t.s.inTx(ctx, func(tx *storeTx) error {
		if a.Target.RunID != "" || a.Target.NodeID != "" || a.ResultReplay || a.LogTailAttempt != 0 {
			return bindingRefusal()
		}
		if err := acquireLockSet(ctx, tx, func() lockSet {
			set := discoverAuthorityLocks(ctx, tx, []capability.AuthorityRef{a.Principal.Authority})
			return discoverTeamDeletionLocks(ctx, tx, set, t.team)
		}); err != nil {
			return err
		}
		if err := t.credentialAdminTx(ctx, tx, a); err != nil {
			return err
		}
		p, err := resolveTeamAuthorityTx(ctx, tx, t.team, a.Principal.Authority, sameTeam)
		if err != nil {
			return err
		}
		role, err := t.roleTx(ctx, tx, p.Capability.Subject.ID)
		if err != nil {
			return err
		}
		if role != RoleOwner {
			return ErrRoleAboveOwn
		}
		hasOther, err := tx.operator.accountHasOtherTeamTx(ctx, tx, p.Capability.Subject.ID, string(t.team))
		if err != nil {
			return err
		}
		if !hasOther {
			return ErrOnlyTeam
		}
		if _, err := t.markForDeletionTx(ctx, tx, p.Capability.Subject.ID, tx.now(ctx)); err != nil {
			return err
		}
		out, err = teamDeletionTx(ctx, tx, t.team)
		if err != nil {
			return err
		}
		return recordMutationAuditTx(ctx, tx, t.team, auditPrincipalActor(p), "DeleteAuthorizedTeam", string(t.team))
	})
	if err != nil {
		return TeamDeletion{}, err
	}
	return out, nil
}

func (op *Operator) accountHasOtherTeamTx(ctx context.Context, tx *storeTx, accountID, excludedTeam string) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memberships WHERE account_id=? AND team<>?`, accountID, excludedTeam).Scan(&count)
	return count > 0, err
}

// safety: authorizeRunControlTx checks the caller may change this run through the route, and locks it. Only the run's
// creator or a team admin may: a member who did not start the run is refused with the action named.
func (t *Tenant) authorizeRunControlTx(ctx context.Context, tx *storeTx, a capability.Authorized, method, pattern, action string) (capability.Principal, RunRow, error) {
	if a.Target.Team != string(t.team) || a.Target.RunID == "" || a.Target.NodeID != "" || a.ResultReplay || a.LogTailAttempt != 0 {
		return capability.Principal{}, RunRow{}, bindingRefusal()
	}
	p, err := resolveTeamAuthorityTx(ctx, tx, t.team, a.Principal.Authority, sameTeam)
	if err != nil {
		return capability.Principal{}, RunRow{}, err
	}
	route, ok := capability.LookupRoute(method, pattern)
	if !ok || len(route.Access) != 1 || !reflect.DeepEqual(a.Access, route.Access[0]) {
		return capability.Principal{}, RunRow{}, bindingRefusal()
	}
	target := a.Target
	target.RunID = ""
	if _, err := capability.Authorize(ctx, tx, route, capability.Authenticated{Principal: p, Method: route.Method, Pattern: route.Path, Live: []capability.LiveAccess{{RuleIndex: 0}}}, target); err != nil {
		return capability.Principal{}, RunRow{}, err
	}
	if err := lockStateRunTx(ctx, tx, t.team, a.Target.RunID); err != nil {
		return capability.Principal{}, RunRow{}, missingControlRun(err)
	}
	run, err := readRunTx(ctx, tx, t.team, a.Target.RunID)
	if err != nil {
		return capability.Principal{}, RunRow{}, missingControlRun(err)
	}
	if !slices.Contains(p.Capability.Grants, capability.TeamAdmin) {
		var creator, kind string
		if err := tx.QueryRowContext(ctx, `SELECT created_principal,created_subject_kind FROM runs WHERE team=? AND id=?`, t.team, run.ID).Scan(&creator, &kind); err != nil {
			return capability.Principal{}, RunRow{}, err
		}
		if p.Capability.Subject.Kind != capability.SubjectAccount || kind != string(capability.SubjectAccount) || creator != p.Capability.Subject.ID {
			return capability.Principal{}, RunRow{}, authorityError(hosterr.Forbidden, action+" a run created by someone else requires team.admin; ask a team administrator to do it")
		}
	}
	return p, run, nil
}

// safety: controlRunMissingError marks a not-found that came from the controlled run itself, so a delete can treat an
// already-deleted run as done without also treating a missing authority or grant as done. It keeps the original
// error's message and ErrNotFound identity.
type controlRunMissingError struct{ error }

func (e controlRunMissingError) Unwrap() error { return e.error }

func missingControlRun(err error) error {
	if errors.Is(err, ErrNotFound) {
		return controlRunMissingError{err}
	}
	return err
}

// safety: controlledRunGone reports whether authorizing run control failed only because the run no longer exists.
func controlledRunGone(err error) bool { return errors.As(err, new(controlRunMissingError)) }

// DeleteAuthorizedRun removes a finished run under current control authority. Once the run is known deletable,
// deleteLogs removes its log objects before the records go; if it fails, the run, its log slots and their counted
// bytes stay. A nil deleteLogs means the deployment stores no log objects.
func (t *Tenant) DeleteAuthorizedRun(ctx context.Context, a capability.Authorized, deleteLogs func(context.Context) error) error {
	return t.s.inTx(ctx, func(tx *storeTx) error {
		p, run, err := t.authorizeRunControlTx(ctx, tx, a, "DELETE", "/api/v1/runs/{run}", "deleting")
		if controlledRunGone(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if run.FinishedAt == nil {
			return authorityError(apierr.Conflict, "run is still active")
		}
		var held int
		if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN
 EXISTS(SELECT 1 FROM nodes WHERE team=? AND run_id=? AND claimed_by IS NOT NULL) OR
 EXISTS(SELECT 1 FROM triggers WHERE team=? AND id=? AND claimed_by IS NOT NULL) OR
 EXISTS(SELECT 1 FROM eval_units WHERE team=? AND run_id=? AND claimed_by IS NOT NULL) THEN 1 ELSE 0 END`, t.team, a.Target.RunID, t.team, a.Target.RunID, t.team, a.Target.RunID).Scan(&held); err != nil {
			return err
		}
		if held != 0 {
			return authorityError(apierr.Conflict, "run still has claimed work")
		}
		// safety: a saved upload URL could recreate a deleted log object, uncounted, until its slot's deadline.
		var signed sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(created_at) FROM log_slots WHERE team=? AND run_id=?`, t.team, a.Target.RunID).Scan(&signed); err != nil {
			return err
		}
		if deadline := time.Unix(0, signed.Int64).Add(limits.LogUploadURLTTL); signed.Valid && tx.now(ctx).Before(deadline) {
			return authorityError(apierr.Conflict, "this run's logs are still uploading; try again after "+deadline.UTC().Format(time.RFC3339))
		}
		if err := refuseRunDeletionTx(ctx, tx, t.team, a.Target.RunID, run.Lineage.ParentRunID, tx.now(ctx)); err != nil {
			return err
		}
		if _, err := resolveTeamAuthorityTx(ctx, tx, t.team, a.Principal.Authority, sameTeam); err != nil {
			return err
		}
		if deleteLogs != nil {
			if err := deleteLogs(ctx); err != nil {
				return &apierr.Error{Code: hosterr.Unavailable, Message: "run logs could not be deleted; the run is kept, try again"}
			}
		}
		if _, err := tx.execContext(ctx, `DELETE FROM pipeline_success_pins WHERE team=? AND run_id=?`, t.team, a.Target.RunID); err != nil {
			return err
		}
		if err := tx.operator.recordAudit(ctx, tx, auditContext{At: tx.now(ctx), Team: t.team, Actor: auditPrincipalActor(p)}, auditRunDeletion{RunID: a.Target.RunID}); err != nil {
			return err
		}
		tx.noteRunChange(t.team, a.Target.RunID)
		_, err = tx.execContext(ctx, `DELETE FROM runs WHERE team=? AND id=?`, t.team, a.Target.RunID)
		return err
	})
}
