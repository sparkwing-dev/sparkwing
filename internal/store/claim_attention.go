package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// safety: a claim hides the reason without writing the run row.
const runAttentionColumn = `COALESCE((SELECT n.attention_reason FROM nodes n
 WHERE n.team = runs.team AND n.run_id = runs.id AND n.ready_at IS NOT NULL AND n.claimed_by IS NULL
   AND n.` + nodeNotDone + ` AND n.attention_reason != ''
 ORDER BY n.node_id LIMIT 1), '')`

type runnerPoll struct {
	UnitDemand
	ObservedAt time.Time `json:"observed_at"`
}

// RecordRunnerPoll stores a live claimant's advertised labels and platform with the store clock.
func (o *Operator) RecordRunnerPoll(ctx context.Context, observation UnitDemand) error {
	if err := ValidateRunnerLabels(observation.Labels); err != nil {
		return err
	}
	if observation.MaxConcurrent < 0 {
		return authorityError(apierr.BadRequest, "runner concurrency must not be negative")
	}
	observation.Labels = match.SelfAsserted(observation.Labels)
	raw, err := json.Marshal(observation.Labels)
	if err != nil {
		return err
	}
	return o.s.inTx(ctx, func(tx *storeTx) error {
		ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: observation.CapabilityPrefix}
		if err := tx.operator.lockAuthorityTx(ctx, tx, []capability.AuthorityRef{ref}, ref.ID); err != nil {
			return err
		}
		chain, err := authorityChainTx(ctx, tx, ref, false)
		if err != nil {
			return err
		}
		principal := chain[0].principal
		facts, err := claimantFactsTx(ctx, tx, chain, runspec.Request{})
		if err != nil {
			return err
		}
		here, err := hereObserverTx(ctx, tx, principal)
		if err != nil {
			return err
		}
		c := principal.Capability
		if err := checkRunnerLabelsTx(ctx, tx, chain, observation.Labels); err != nil {
			return err
		}
		if !facts.Observable && !here {
			return authorityError(hosterr.Forbidden, "runner observations require a machine, Actions, local or launcher claimant")
		}
		body, err := json.Marshal(runnerPoll{UnitDemand: observation, ObservedAt: tx.now(ctx)})
		if err != nil {
			return err
		}
		_, err = tx.execContext(ctx, `UPDATE capabilities SET advertised_labels_json=?,claim_observation_json=?,last_used_at=? WHERE COALESCE(team,'')=? AND prefix=?`, raw, body, tx.now(ctx).UnixNano(), c.Team, observation.CapabilityPrefix)
		return err
	})
}

// RegisteredAgent is a live agent credential of a team, online or not.
type RegisteredAgent struct {
	Name, CapabilityPrefix string
	// Profile combines enrollment and granted identity with last observed labels.
	Profile  match.Profile
	LastSeen time.Time
	poll     *runnerPoll
}

// ListRegisteredAgents reads this tenant's live machine claimants and observed labels.
func (t *Tenant) ListRegisteredAgents(ctx context.Context) ([]RegisteredAgent, error) {
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackOrLog(tx)
	out, err := registeredAgentsTx(ctx, tx, t.team)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func registeredAgentsTx(ctx context.Context, tx *storeTx, team Team) ([]RegisteredAgent, error) {
	agents, err := registeredAgentObservationsTx(ctx, tx, team)
	if err != nil {
		return nil, err
	}
	var out []RegisteredAgent
	for _, observed := range agents {
		agent, err := registeredAgentTx(ctx, tx, team, observed)
		if unavailableRunner(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if agent != nil {
			out = append(out, *agent)
		}
	}
	return out, nil
}

func registeredAgentObservationsTx(ctx context.Context, tx *storeTx, team Team) ([]RegisteredAgent, error) {
	now := tx.now(ctx)
	rows, err := tx.queryContext(ctx, `SELECT prefix,advertised_labels_json,last_used_at,claim_observation_json FROM capabilities
 WHERE team=? AND subject_kind='machine' AND audience='controller' AND bind_kind='none'
 AND `+liveCredentialSQL("")+` ORDER BY prefix`, team, now.UnixNano(), now.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var observations []RegisteredAgent
	for rows.Next() {
		var a RegisteredAgent
		var advertised, body []byte
		var used sql.NullInt64
		if err := rows.Scan(&a.CapabilityPrefix, &advertised, &used, &body); err != nil {
			return nil, err
		}
		if len(advertised) > 0 {
			if err := json.Unmarshal(advertised, &a.Profile.Labels); err != nil {
				return nil, fmt.Errorf("decode agent labels: %w", err)
			}
			a.Profile.Labels = match.SelfAsserted(a.Profile.Labels)
		}
		if used.Int64 > 0 {
			a.LastSeen = time.Unix(0, used.Int64).UTC()
		}
		if len(body) > 0 {
			a.poll = &runnerPoll{}
			if err := json.Unmarshal(body, a.poll); err != nil {
				return nil, err
			}
			if a.poll.ObservedAt.IsZero() || a.poll.ObservedAt.After(now) {
				return nil, authorityError(hosterr.IntegrityFailure, "invalid runner label observation")
			}
		}
		observations = append(observations, a)
	}
	return observations, rows.Err()
}

func registeredAgentTx(ctx context.Context, tx *storeTx, team Team, observed RegisteredAgent) (*RegisteredAgent, error) {
	chain, err := authorityChainTx(ctx, tx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: observed.CapabilityPrefix}, false)
	if err != nil {
		return nil, err
	}
	principal := chain[0].principal
	if principal.Capability.Team != string(team) || !registeredClaimant(principal.Capability) {
		return nil, nil
	}
	profile := match.Profile{}
	if tx.store.claimProfiles != nil {
		profile, err = tx.store.claimProfiles.ResolveClaimProfile(ctx, principal)
		if err != nil {
			return nil, err
		}
	}
	profile = authenticatedClaimProfile(principal.Capability, profile, false)
	profile.Labels = observed.Profile.Labels
	observed.Name, observed.Profile = profile.Name, profile
	return &observed, nil
}

func actionsClaimant(c capability.Capability) bool {
	return c.Subject.Kind == capability.SubjectMachine && c.Audience == capability.Controller && c.Binding.Kind == capability.BindingPush && (slices.Contains(c.Grants, capability.NodesClaim) || slices.Contains(c.Grants, capability.TriggersClaim))
}

func registeredClaimant(c capability.Capability) bool {
	return c.Subject.Kind == capability.SubjectMachine && c.Audience == capability.Controller && c.Binding.Kind == capability.BindingNone && (slices.Contains(c.Grants, capability.NodesClaim) || slices.Contains(c.Grants, capability.TriggersClaim) || launcherClaimant(c))
}

// WaitingNode is a ready node no agent holds, with what a claim of it checks.
type WaitingNode struct {
	RunID, NodeID string
	Team          Team
	ReadyAt       int64
	Selector      []string
	Repo          match.Repository
	Attention     string
	AllowedPools  []string
}

// WaitingNodeCursor resumes a page in readiness order.
type WaitingNodeCursor struct {
	ReadyAt int64
	RunID   string
	NodeID  string
}

// ListWaitingNodes lists up to limit ready nodes, ordered by readiness, run and node
// after the key after, that first became ready before readyBefore and that no
// agent has claimed. A controller-dispatched node's wait is explained by its
// run's unclaimed-work notice, so it is not listed.
func (o *Operator) ListWaitingNodes(ctx context.Context, readyBefore time.Time, after WaitingNodeCursor, limit int) ([]WaitingNode, error) {
	if limit <= 0 {
		return nil, errors.New("waiting node limit must be positive")
	}
	if after == (WaitingNodeCursor{}) {
		after.ReadyAt = math.MinInt64
	}
	q := claimSQL{dialect: o.s.dialect}
	rows, err := o.s.query(ctx, `SELECT n.run_id,n.node_id,n.team,n.ready_at,n.execution_json,n.attention_reason,
       r.repo_display,r.request_json,`+q.allowedPools("r.team", q.at(q.blob("r.request_json"), "provenance"))+`
  FROM nodes n JOIN runs r ON r.id=n.run_id AND r.team=n.team
 WHERE n.ready_at IS NOT NULL AND n.ready_at < ?
   AND n.claimed_by IS NULL AND n.status='pending' AND n.cancel_requested_at IS NULL
   AND r.status IN ('pending','running') AND r.cancel_requested_at IS NULL
   AND r.dispatch='host' AND r.intake_mode='execute'
   AND (n.ready_at,n.run_id,n.node_id) > (?,?,?)
 ORDER BY n.ready_at,n.run_id,n.node_id LIMIT ?`, readyBefore.UnixNano(), after.ReadyAt, after.RunID, after.NodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WaitingNode
	for rows.Next() {
		var n WaitingNode
		var execution, request, pools []byte
		if err := rows.Scan(&n.RunID, &n.NodeID, &n.Team, &n.ReadyAt, &execution, &n.Attention,
			&n.Repo.URL, &request, &pools); err != nil {
			return nil, err
		}
		var settings runspec.JobExecutionSettings
		if err := json.Unmarshal(execution, &settings); err != nil {
			return nil, fmt.Errorf("decode waiting job %s/%s: %w", n.RunID, n.NodeID, err)
		}
		n.Selector = settings.Requires.Value
		if err := json.Unmarshal(pools, &n.AllowedPools); err != nil {
			return nil, fmt.Errorf("decode waiting run pools: %w", err)
		}
		var seal runspec.SealedRequest
		if err := json.Unmarshal(request, &seal); err != nil {
			return nil, fmt.Errorf("decode waiting run request: %w", err)
		}
		if n.Repo.URL == "" {
			n.Repo.URL = seal.Request.Git.Repository.Display
		}
		switch runner := seal.Request.Options.Runner.Value; runner.Kind {
		case runspec.RunnerName:
			n.Selector = append(n.Selector, "name="+runner.Value)
		case runspec.RunnerLabel:
			n.Selector = append(n.Selector, runner.Value)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// NodeAttention is why one waiting node has no agent to claim it; an empty
// Reason clears the record.
type NodeAttention struct {
	Team          Team
	RunID, NodeID string
	Reason        string
}

// perf: bound each write to 200 rows and 800 parameters.
const nodeAttentionWriteBatch = 200

// SetNodeAttention records the reasons for nodes still in the ready queue.
func (o *Operator) SetNodeAttention(ctx context.Context, updates []NodeAttention) error {
	var errs []error
	for batch := range slices.Chunk(updates, nodeAttentionWriteBatch) {
		if err := o.setNodeAttentionBatch(ctx, batch); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (o *Operator) setNodeAttentionBatch(ctx context.Context, batch []NodeAttention) error {
	args := make([]any, 0, 4*len(batch))
	seen := make(map[[3]string]struct{}, len(batch))
	for i, update := range batch {
		key := [3]string{string(update.Team), update.RunID, update.NodeID}
		if _, duplicate := seen[key]; duplicate {
			return errors.Join(o.setNodeAttentionBatch(ctx, batch[:i]), o.setNodeAttentionBatch(ctx, batch[i:]))
		}
		seen[key] = struct{}{}
		args = append(args, key[0], key[1], key[2], update.Reason)
	}

	values := strings.Repeat("(?,?,?,?),", len(batch)-1) + "(?,?,?,?)"
	query := `WITH changes(team,run_id,node_id,reason) AS (VALUES ` + values + `),
 eligible AS (
   SELECT n.team,n.run_id,n.node_id,c.reason
   FROM changes c JOIN nodes n ON n.team=c.team AND n.run_id=c.run_id AND n.node_id=c.node_id
   WHERE n.ready_at IS NOT NULL AND n.claimed_by IS NULL AND n.status='pending' AND n.cancel_requested_at IS NULL
   AND EXISTS (SELECT 1 FROM runs r WHERE r.team=n.team AND r.id=n.run_id
               AND r.status IN ('pending','running') AND r.cancel_requested_at IS NULL)` + o.s.nodeAttentionLock(len(batch) > 1) + `)
 UPDATE nodes SET attention_reason=e.reason FROM eligible e
 WHERE nodes.team=e.team AND nodes.run_id=e.run_id AND nodes.node_id=e.node_id
 RETURNING nodes.team,nodes.run_id`
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		rows, err := tx.queryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var team Team
			var run string
			if err := rows.Scan(&team, &run); err != nil {
				return errors.Join(err, rows.Close())
			}
			tx.noteRunChange(team, run)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err == nil || len(batch) == 1 || ctx.Err() != nil || errors.Is(err, errControllerFenced) {
		return err
	}
	// safety: a failed batch releases its locks before retry. Only a single
	// node can wait, and a rejected row does not discard successful reasons.
	mid := len(batch) / 2
	return errors.Join(o.setNodeAttentionBatch(ctx, batch[:mid]), o.setNodeAttentionBatch(ctx, batch[mid:]))
}

func consumeClaimSlotTx(ctx context.Context, tx *storeTx, prefix, team string) error {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT claim_observation_json FROM capabilities WHERE prefix=? AND COALESCE(team,'')=?`, prefix, team).Scan(&raw); err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	var poll runnerPoll
	if err := json.Unmarshal(raw, &poll); err != nil {
		return err
	}
	slots := 1
	if poll.FreeSlots != nil {
		slots = *poll.FreeSlots
	}
	slots = max(0, slots-1)
	poll.FreeSlots = &slots
	raw, err := json.Marshal(poll)
	if err != nil {
		return err
	}
	_, err = tx.execContext(ctx, `UPDATE capabilities SET claim_observation_json=? WHERE prefix=? AND COALESCE(team,'')=?`, raw, prefix, team)
	return err
}
