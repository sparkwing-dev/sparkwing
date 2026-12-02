package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

type claimContextTerms struct {
	Value []string `json:"value"`
}

type claimContextPlacement struct {
	Requires claimContextTerms `json:"requires"`
	Prefers  claimContextTerms `json:"prefers"`
}

type claimContextRun struct {
	sealed     claimContextRequest
	placement  *runspec.RepositoryPlacement
	options    *claimContextPlacement
	guards     runspec.Guards
	foreground bool

	repoKey, repoDisplay, repository, dispatch, subject, principal string
}

type claimContextRequest struct {
	RunID   string `json:"run_id"`
	Request struct {
		Mode     runspec.IntakeMode      `json:"mode"`
		Dispatch runspec.Dispatch        `json:"dispatch"`
		Burst    *runspec.BurstPlacement `json:"burst"`
		Options  struct {
			Runner   runspec.Optional[runspec.RunnerSelection] `json:"runner"`
			Requires claimContextTerms                         `json:"requires"`
		} `json:"options"`
		Git struct {
			Repository struct {
				Display string `json:"display"`
			} `json:"repository"`
		} `json:"git"`
		OriginMachine   string                       `json:"origin_machine"`
		LocalForeground bool                         `json:"local_foreground"`
		Placement       *runspec.RepositoryPlacement `json:"placement,omitempty"`
	} `json:"request"`
	// safety: pool access rules read these, so units sharing a context share pool access.
	Provenance struct {
		Trust            runspec.TrustClass `json:"trust"`
		Ref              string             `json:"ref"`
		ProvenRepository runspec.RepoKey    `json:"proven_repository"`
		VerifiedDefault  bool               `json:"verified_default_branch"`
	} `json:"provenance"`
}

func readClaimContextRunTx(ctx context.Context, tx *storeTx, team Team, runID string) (claimContextRun, error) {
	var run claimContextRun
	var request, spec []byte
	if err := tx.QueryRowContext(ctx, `SELECT request_json,COALESCE(claim_spec_json,spec_json),repo_key,repo_display,repo_identity,dispatch,created_subject_kind,created_principal FROM runs WHERE team=? AND id=?`, team, runID).Scan(&request, &spec, &run.repoKey, &run.repoDisplay, &run.repository, &run.dispatch, &run.subject, &run.principal); err != nil {
		return claimContextRun{}, err
	}
	if err := json.Unmarshal(request, &run.sealed); err != nil {
		return claimContextRun{}, err
	}
	if !runspec.AppRepositoryTrust().Has(run.sealed.Provenance.Trust) {
		run.sealed.Provenance.Ref = ""
	}
	var accepted struct {
		Resolved struct {
			Settings struct {
				Options *claimContextPlacement `json:"options"`
			} `json:"settings"`
			Guards runspec.Guards `json:"guards"`
		} `json:"resolved"`
	}
	if len(spec) > 0 {
		if err := json.Unmarshal(spec, &accepted); err != nil {
			return claimContextRun{}, err
		}
	}
	run.options, run.guards = accepted.Resolved.Settings.Options, accepted.Resolved.Guards
	run.foreground = run.sealed.RunID == runID
	run.placement, run.sealed.Request.Placement = run.sealed.Request.Placement, nil
	return run, nil
}

func (run claimContextRun) id(nodeID string, kind capability.UnitKind, requirements string, execution []byte) (string, error) {
	var placement claimContextPlacement
	if len(execution) > 0 {
		if err := json.Unmarshal(execution, &placement); err != nil {
			return "", err
		}
	}
	var tiers []runspec.RepositoryTier
	if kind == capability.UnitNode {
		tiers = run.placement.ForJob(nodeID)
	}
	// Missing resolved options retain request fallback; an explicit empty object does not.
	return stateHash(struct {
		Kind                                                           capability.UnitKind
		Requirements                                                   string
		Request                                                        any
		Provenance                                                     any
		Options                                                        *claimContextPlacement
		Guards                                                         runspec.Guards
		Execution                                                      claimContextPlacement
		RepoKey, RepoDisplay, Repository, Dispatch, Subject, Principal string
		Foreground                                                     bool
		Placement                                                      []runspec.RepositoryTier `json:",omitempty"`
	}{kind, requirements, run.sealed.Request, run.sealed.Provenance, run.options, run.guards, placement, run.repoKey, run.repoDisplay, run.repository, run.dispatch, run.subject, run.principal, run.foreground, tiers})
}

const claimContextInsertSQL = `INSERT INTO claim_contexts(team,id,requirements,unit_kind,overflow_account,overflow_minutes)
VALUES (?,?,?,?,?,?) ON CONFLICT(team,id) DO UPDATE SET unit_kind=excluded.unit_kind WHERE FALSE`

func (run claimContextRun) persistTx(ctx context.Context, tx *storeTx, team Team, id, requirements string, kind capability.UnitKind) error {
	var account, minutes any
	if run.sealed.Request.Burst != nil {
		account, minutes = run.principal, run.sealed.Request.Burst.OverflowMinutes
	}
	// safety: PostgreSQL locks the conflicting context before checking WHERE, so retirement cannot remove it
	// before its unit is inserted. SQLite serializes writes in this transaction.
	_, err := tx.execContext(ctx, claimContextInsertSQL, team, id, requirements, kind, account, minutes)
	return err
}

// safety: a context shares only immutable policy inputs; readiness and authority stay in the claim predicate.
func persistClaimContextTx(ctx context.Context, tx *storeTx, team Team, runID, nodeID string, kind capability.UnitKind, requirements string, execution []byte) (string, error) {
	run, err := readClaimContextRunTx(ctx, tx, team, runID)
	if err != nil {
		return "", err
	}
	id, err := run.id(nodeID, kind, requirements, execution)
	if err != nil {
		return "", err
	}
	return id, run.persistTx(ctx, tx, team, id, requirements, kind)
}

func retireClaimContextTx(ctx context.Context, tx *storeTx, team Team, unit UnitRef) error {
	query := `SELECT claim_context FROM triggers WHERE team=? AND id=? AND status IN ('done','failed')`
	clear := `UPDATE triggers SET claim_context='' WHERE team=? AND id=?`
	args := []any{team, unit.RunID}
	if unit.Kind == capability.UnitNode {
		query = `SELECT claim_context FROM nodes WHERE team=? AND run_id=? AND node_id=? AND status='done'`
		clear = `UPDATE nodes SET claim_context='' WHERE team=? AND run_id=? AND node_id=?`
		args = append(args, unit.NodeID)
	}
	var id string
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := tx.execContext(ctx, clear, args...); err != nil {
		return err
	}
	return deleteUnusedClaimContextTx(ctx, tx, team, id)
}

func deleteUnusedClaimContextTx(ctx context.Context, tx *storeTx, team Team, id string) error {
	if err := tx.QueryRowContext(ctx, `SELECT id FROM claim_contexts WHERE team=? AND id=?`+tx.forUpdate(), team, id).Scan(&id); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err := tx.execContext(ctx, `DELETE FROM claim_contexts WHERE team=? AND id=? AND NOT EXISTS (SELECT 1 FROM nodes WHERE team=? AND claim_context_ref=?) AND NOT EXISTS (SELECT 1 FROM triggers WHERE team=? AND claim_context_ref=?)`, team, id, team, id, team, id)
	return err
}
