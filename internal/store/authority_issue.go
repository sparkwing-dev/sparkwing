package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/match"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// issue persists one capability within its intake, claim or exchange transaction.
// Raw must not leave the transaction until its commit succeeds.
func (s *Store) issue(ctx context.Context, tx *storeTx, request capability.IssueRequest) (capability.Issued, error) {
	return s.issueTx(ctx, tx, request, nil)
}

func (s *Store) issueTx(ctx context.Context, tx *storeTx, request capability.IssueRequest, prospective *awardRow) (capability.Issued, error) {
	if tx == nil || tx.store != s {
		return capability.Issued{}, authorityError(apierr.BadRequest, "issuance requires this store's transaction")
	}
	variants := 0
	for _, present := range []bool{request.Provision != nil, request.Delegate != nil, request.Award != nil, request.Exchange != nil} {
		if present {
			variants++
		}
	}
	if variants != 1 {
		return capability.Issued{}, authorityError(apierr.BadRequest, "issuance requires exactly one variant")
	}
	if request.Provision != nil {
		if err := capability.ValidateProvisionSeed(*request.Provision); err != nil {
			return capability.Issued{}, err
		}
	}
	var c capability.Capability
	var err error
	switch {
	case request.Kind == capability.Award && request.Award != nil:
		c, err = awardCapabilityTx(ctx, tx, *request.Award, prospective)
	case request.Kind == capability.Exchange && request.Exchange != nil:
		c, err = exchangeCapabilityTx(ctx, tx, *request.Exchange)
	case request.Kind == capability.Delegate && request.Provision != nil:
		c, err = provisionCapabilityTx(ctx, tx, *request.Provision)
	case request.Kind == capability.Delegate && request.Delegate != nil:
		c, err = delegateCapabilityTx(ctx, tx, *request.Delegate)
	default:
		return capability.Issued{}, authorityError(apierr.BadRequest, "issuance kind does not match variant")
	}
	if err != nil {
		return capability.Issued{}, err
	}
	// Setup may revoke its authorizer before the audit is recorded.
	actor := auditActor{system: auditController}
	if request.Provision != nil && request.Provision.Authority != nil {
		p, err := resolveProvisionAuthorityTx(ctx, tx, *request.Provision.Authority, request.Provision.ConsoleProof)
		if err != nil {
			return capability.Issued{}, err
		}
		actor = auditPrincipalActor(p)
	} else if request.Delegate != nil {
		p, err := tx.ResolveAuthority(ctx, request.Delegate.Parent)
		if err != nil {
			return capability.Issued{}, err
		}
		actor = auditPrincipalActor(p)
	}
	seed := ""
	if request.Provision != nil {
		seed = request.Provision.Seed
	}
	var omission *NodeStartupOmission
	if c.Unit == capability.UnitNode && c.Delivery == capability.DeliveryDirect && (c.Issuance == capability.Award || c.Issuance == capability.Exchange) {
		if tx.store.compactExchange && request.Exchange != nil && request.Exchange.CompactJob && tx.dialect == DialectPostgres && c.Billing != nil && c.Billing.ExecutorClass == TierCloud {
			omission, err = compactStartupOmissionTx(ctx, tx, c)
		}
		if omission == nil && err == nil {
			omission, err = evaluateNodeStartupOmissionTx(ctx, tx, c)
		}
		if err != nil {
			return capability.Issued{}, err
		}
	}
	if request.Exchange != nil {
		bootstrap := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: request.Exchange.BootstrapPrefix}
		if err := tx.operator.revokeAuthorityTx(ctx, tx, bootstrap); err != nil {
			return capability.Issued{}, err
		}
	}
	issued, err := persistIssuedCapabilityTx(ctx, tx, c, seed, omission, request.Provision)
	if err != nil {
		return capability.Issued{}, err
	}
	c = issued.Capability
	if request.Provision != nil {
		if err := recordProvisionCreatorTx(ctx, tx, *request.Provision, c); err != nil {
			return capability.Issued{}, err
		}
		if request.Provision.Kind == capability.ProvisionBootstrap && tx.rotatingRoot == nil {
			result, err := tx.execContext(ctx, `UPDATE settings SET value=? WHERE key='bootstrap_admin'`, []byte(c.Prefix))
			if err != nil {
				return capability.Issued{}, err
			}
			if err := requireOneRow(result, "bootstrap gate"); err != nil {
				return capability.Issued{}, err
			}
		}
		if err := tx.operator.finishBootstrapSetupTx(ctx, tx, c); err != nil {
			return capability.Issued{}, err
		}
	}
	if request.Exchange != nil {
		if err := bindExchangedUnitTx(ctx, tx, c, request.Exchange.BootstrapPrefix); err != nil {
			return capability.Issued{}, err
		}
	}
	// safety: Register only writers so unused reservations cannot leave an unsealable stream.
	if (request.Award != nil || request.Exchange != nil) && c.Delivery == capability.DeliveryDirect && c.Unit != capability.UnitNode && c.Purpose != capability.PurposeHere {
		unit := blob.LogUnit{Kind: blob.LogUnitKind(c.Unit), Generation: c.Binding.Generation}
		if c.Unit == capability.UnitEval {
			unit.Generation = c.Binding.Expansion.Generation
			unit.Source = &blob.LogSource{NodeID: c.Binding.NodeID, Generation: c.Binding.Generation}
		}
		if err := createLogStreamTx(ctx, tx, blob.LogSubject{Kind: blob.LogOwnerUnit, Team: c.Team, RunID: c.Binding.RunID, Unit: &unit}); err != nil {
			return capability.Issued{}, err
		}
	}
	if request.Award != nil {
		var price *CreditRate
		if prospective != nil {
			price = prospective.selectedPrice
		}
		if err := persistUnitBillingTx(ctx, tx, c, price); err != nil {
			return capability.Issued{}, err
		}
		if err := observeUnitTx(ctx, tx, c.Prefix); err != nil {
			return capability.Issued{}, err
		}
	}
	if request.Provision != nil || request.Delegate != nil {
		context := auditContext{At: tx.now(ctx), Team: Team(c.Team), Actor: actor}
		payload := auditCredential{Operation: "token.minted", Credential: digestAudit(c.Prefix)}
		if err := tx.operator.recordAudit(ctx, tx, context, payload); err != nil {
			return capability.Issued{}, err
		}
		if request.Provision != nil && tx.rotatingRoot == nil && auditOneOf(request.Provision.Kind, string(capability.ProvisionMachine), string(capability.ProvisionService), string(capability.ProvisionActions)) {
			payload.Operation = "runner.enrolled"
			if err := tx.operator.recordAudit(ctx, tx, context, payload); err != nil {
				return capability.Issued{}, err
			}
		}
	}
	return issued, nil
}

func encodeAwardUnit(unit UnitRef) (string, error) {
	if unit.Kind == capability.UnitTrigger || unit.Kind == capability.UnitPlan {
		return string(unit.RunID), nil
	}
	body, err := json.Marshal(unit)
	return string(body), err
}

func decodeAwardUnit(kind capability.UnitKind, id string) (UnitRef, error) {
	if kind == capability.UnitTrigger || kind == capability.UnitPlan {
		return UnitRef{Kind: kind, RunID: runspec.RunID(id)}, nil
	}
	var unit UnitRef
	if err := json.Unmarshal([]byte(id), &unit); err != nil {
		return unit, authorityError(apierr.BadRequest, "invalid award unit identity")
	}
	if unit.Kind != kind || unit.RunID == "" || unit.NodeID == "" || (kind == capability.UnitEval && unit.SourceGeneration < 0) {
		return unit, authorityError(apierr.BadRequest, "invalid award unit identity")
	}
	if kind == capability.UnitEval {
		var source struct{ SourceGeneration *int64 }
		if err := json.Unmarshal([]byte(id), &source); err != nil || source.SourceGeneration == nil {
			return unit, authorityError(apierr.BadRequest, "evaluation award requires an explicit source generation")
		}
	}
	return unit, nil
}

type awardRow struct {
	lockedInputs                                   *awardRow
	selectedPrice                                  *CreditRate
	team, run, node, holder, prefix, repo, display string
	generation, attempt, created                   int64
	expiry, lease, cancel                          sql.NullInt64
	request, spec, runSpec                         []byte
}

func (op *Operator) loadAwardRowTx(ctx context.Context, tx *storeTx, spec capability.AwardSpec) (awardRow, error) {
	return op.loadAwardRowAtTx(ctx, tx, spec, nil)
}

func (op *Operator) loadAwardRowAtTx(ctx context.Context, tx *storeTx, spec capability.AwardSpec, now *time.Time) (awardRow, error) {
	unit, err := decodeAwardUnit(spec.Unit, spec.UnitID)
	if err != nil {
		return awardRow{}, err
	}
	if err := tx.operator.lockUnitsTx(ctx, tx, []UnitRef{unit}); err != nil {
		return awardRow{}, err
	}
	row := awardRow{run: string(unit.RunID), node: string(unit.NodeID)}
	switch spec.Unit {
	case capability.UnitTrigger, capability.UnitPlan:
		err = tx.QueryRowContext(ctx, "SELECT team,COALESCE(claimed_by,''),capability_prefix,generation,expires_at,lease_expires_at,created_at,cancel_requested_at FROM triggers WHERE id = ? AND unit_kind = ?", unit.RunID, string(spec.Unit)).Scan(&row.team, &row.holder, &row.prefix, &row.generation, &row.expiry, &row.lease, &row.created, &row.cancel)
	case capability.UnitNode:
		err = tx.QueryRowContext(ctx, "SELECT n.team,COALESCE(n.claimed_by,''),n.capability_prefix,n.generation,n.attempt,n.lease_expires_at,n.cancel_requested_at,n.spec_json FROM runs r JOIN nodes n ON n.team=r.team AND n.run_id=r.id WHERE r.id=? AND n.node_id=? AND n.status<>'done'", unit.RunID, unit.NodeID).Scan(&row.team, &row.holder, &row.prefix, &row.generation, &row.attempt, &row.lease, &row.cancel, &row.spec)
	case capability.UnitEval:
		err = tx.QueryRowContext(ctx, "SELECT team,COALESCE(claimed_by,''),capability_prefix,generation,expires_at,lease_expires_at FROM eval_units WHERE run_id = ? AND source_node_id = ? AND source_generation = ? AND status IN ('pending','claimed','running')", unit.RunID, unit.NodeID, unit.SourceGeneration).Scan(&row.team, &row.holder, &row.prefix, &row.generation, &row.expiry, &row.lease)
	default:
		return row, authorityError(apierr.BadRequest, "unknown award unit")
	}
	if err != nil {
		return row, err
	}
	var status string
	var runCancel sql.NullInt64
	const runQuery = "SELECT status,cancel_requested_at,repo_key,repo_display,request_json,COALESCE(claim_spec_json,spec_json) FROM runs WHERE team = ? AND id = ?"
	needsExpiry := !row.expiry.Valid && (spec.Unit == capability.UnitNode || spec.Unit == capability.UnitEval)
	var facts rowScanner
	if now != nil && !needsExpiry && tx.store.usesPostgresClock() {
		facts = tx.queryRowWithClock(ctx, now, runQuery, row.team, row.run)
	} else {
		facts = tx.QueryRowContext(ctx, runQuery, row.team, row.run)
	}
	if err := facts.Scan(&status, &runCancel, &row.repo, &row.display, &row.request, &row.runSpec); err != nil {
		return row, err
	}
	if runCancel.Valid || row.cancel.Valid || (status != "pending" && status != "running") {
		return row, authorityError(hosterr.LockHeld, "award run is no longer executable")
	}
	if needsExpiry {
		var err error
		if now != nil && tx.store.usesPostgresClock() {
			err = tx.queryRowWithClock(ctx, now, `SELECT (SELECT expires_at FROM triggers WHERE team=? AND id=?)`, row.team, row.run).Scan(&row.expiry)
		} else {
			err = tx.QueryRowContext(ctx, `SELECT expires_at FROM triggers WHERE team=? AND id=?`, row.team, row.run).Scan(&row.expiry)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return row, err
		}
	}
	if now != nil && !tx.store.usesPostgresClock() {
		*now = tx.now(ctx)
	}
	return row, nil
}

// safety: owners (triggers, then evaluations), then all runs, then all jobs, each in key order;
// see STORE-DATA.md lock order.
func (op *Operator) lockUnitsTx(ctx context.Context, tx *storeTx, units []UnitRef) error {
	type lock struct {
		tier       storeLockTier
		team, run  string
		node       string
		generation int64
	}
	var locks []lock
	for _, unit := range units {
		var team string
		err := tx.QueryRowContext(ctx, `SELECT team FROM runs WHERE id=?`, unit.RunID).Scan(&team)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		locks = append(locks, lock{tier: lockRun, team: team, run: string(unit.RunID)})
		switch unit.Kind {
		case capability.UnitTrigger, capability.UnitPlan:
			locks = append(locks, lock{tier: lockTrigger, team: team, run: string(unit.RunID)})
		case capability.UnitEval:
			locks = append(locks, lock{lockEval, team, string(unit.RunID), string(unit.NodeID), unit.SourceGeneration})
		case capability.UnitNode:
			locks = append(locks, lock{tier: lockNode, team: team, run: string(unit.RunID), node: string(unit.NodeID)})
		}
	}
	var teams []Team
	for _, row := range locks {
		teams = append(teams, Team(row.team))
	}
	if err := lockFinancialTeamsTx(ctx, tx, teams...); err != nil {
		return err
	}
	compare := func(a, b lock) int {
		return compareStoreLocks(storeLockKey{tier: a.tier, keys: [3]string{a.team, a.run, a.node}, generation: a.generation}, storeLockKey{tier: b.tier, keys: [3]string{b.team, b.run, b.node}, generation: b.generation})
	}
	slices.SortFunc(locks, compare)
	for _, l := range slices.Compact(locks) {
		err := lockWorkRowTx(ctx, tx, storeLockKey{tier: l.tier, keys: [3]string{l.team, l.run, l.node}, generation: l.generation}, false)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func awardCapabilityTx(ctx context.Context, tx *storeTx, spec capability.AwardSpec, prospective *awardRow) (capability.Capability, error) {
	policy, ok := awardPolicy(spec.Purpose)
	if !ok || policy.Unit != spec.Unit || (spec.Delivery != capability.DeliveryDirect && spec.Delivery != capability.DeliveryBootstrap) {
		return capability.Capability{}, authorityError(apierr.BadRequest, "invalid award purpose")
	}
	chain, err := authorityChainTx(ctx, tx, spec.Claimant, true)
	if err != nil {
		return capability.Capability{}, err
	}
	claimant := chain[0].principal
	claimOK := false
	for _, g := range policy.ClaimGrants {
		if slices.Contains(claimant.Capability.Grants, g) {
			claimOK = true
		}
	}
	if !claimOK {
		return capability.Capability{}, authorityError(hosterr.Forbidden, "claimant lacks the award grant")
	}
	cloudLauncher := capability.CloudLauncher(claimant.Capability)
	if spec.Delivery == capability.DeliveryBootstrap && (!capability.Launcher(claimant.Capability) || !slices.Contains(capability.BootstrapUnits(), spec.Unit)) {
		return capability.Capability{}, authorityError(hosterr.Forbidden, "bootstrap requires launcher authority")
	}
	var row awardRow
	// safety: the claim writer read these inputs under team, run and unit locks in this transaction.
	// No award or run writes intervene. Other issuance paths still load their own locked inputs.
	if prospective != nil && prospective.lockedInputs != nil && tx.dialect == DialectPostgres {
		row = *prospective.lockedInputs
	} else {
		row, err = tx.operator.loadAwardRowTx(ctx, tx, spec)
		if err != nil {
			return capability.Capability{}, err
		}
	}
	var sealed runspec.SealedRequest
	if err := json.Unmarshal(row.request, &sealed); err != nil {
		return capability.Capability{}, err
	}
	if row.display == "" {
		row.display = sealed.Request.Git.Repository.Display
	}
	if err := checkRepositoryClaimScope(chain, capability.RepositoryIdentity{Key: row.repo, Display: row.display}); err != nil {
		return capability.Capability{}, err
	}
	if err := checkPushClaimScope(ctx, tx, chain, row.repo, sealed.Provenance); err != nil {
		return capability.Capability{}, err
	}
	facts, err := claimantFactsTx(ctx, tx, chain, sealed.Request)
	if err != nil {
		return capability.Capability{}, err
	}
	if spec.Purpose == capability.PurposeHere {
		facts.HostKind, facts.FreshHost = capability.HostHere, false
	}
	if sealed.Provenance.ProvenRepository() != "" && !facts.HostKind.AllowsProvenRepository() {
		return capability.Capability{}, authorityError(hosterr.Forbidden, provenRepositoryHostReason)
	}
	if repositoryScoped(chain) && sealed.Provenance.ProvenRepository() == "" {
		return capability.Capability{}, authorityError(hosterr.Forbidden, repositoryScopedRunnerReason)
	}
	if reason, err := claimantTrustRefusalTx(ctx, tx, Team(row.team), row.run, chain[len(chain)-1].principal.Capability, facts.Launcher, facts.PersistentKubernetes); err != nil {
		return capability.Capability{}, err
	} else if reason != "" {
		return capability.Capability{}, authorityError(hosterr.Forbidden, reason)
	}
	if prospective != nil {
		// safety: the locked row supplies scope; the claim transaction supplies only its next fence.
		if prospective.team != row.team || prospective.run != row.run || prospective.node != row.node || row.holder != "" || row.prefix != "" || prospective.generation != row.generation+1 {
			return capability.Capability{}, holderRefusal()
		}
		row.holder, row.generation, row.lease = prospective.holder, prospective.generation, prospective.lease
	}
	if !cloudLauncher && claimant.Capability.Team != row.team {
		return capability.Capability{}, authorityError(hosterr.Forbidden, "claimant belongs to another team")
	}
	if claimant.Capability.Binding.Kind != capability.BindingNone && claimant.Capability.Binding.RunID != "" && claimant.Capability.Binding.RunID != row.run {
		return capability.Capability{}, authorityError(hosterr.Forbidden, "claimant is bound to another run")
	}
	if row.prefix != "" {
		return capability.Capability{}, authorityError(hosterr.LockHeld, "unit already has an awarded capability")
	}
	here := spec.Purpose == capability.PurposeHere
	if here {
		if spec.HereRunID != row.run || spec.Unit != capability.UnitTrigger {
			return capability.Capability{}, authorityError(apierr.BadRequest, "here award names another run")
		}
	} else if row.generation <= 0 || row.holder != claimant.Capability.Subject.ID || !row.lease.Valid || row.lease.Int64 <= tx.now(ctx).UnixNano() {
		return capability.Capability{}, authorityError(hosterr.LockHeld, "unit is not held by claimant")
	}
	parent := chain[len(chain)-1].principal
	for _, node := range chain {
		if node.principal.Capability.Purpose == capability.PurposeHere {
			parent = node.principal
			break
		}
	}
	if here {
		parent = claimant
	}
	if !here && parent.Capability.Purpose != capability.PurposeHere && claimant.Capability.Subject.Kind == capability.SubjectLocal {
		for _, node := range chain {
			_, err := localRunnerStateTx(ctx, tx, node.principal.Capability.Prefix)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return capability.Capability{}, err
			}
			parent = node.principal
			break
		}
	}
	c := capability.Capability{Team: row.team, Subject: claimant.Capability.Subject, Audience: capability.Controller, Issuance: capability.Award, Unit: spec.Unit, UnitID: spec.UnitID, Purpose: spec.Purpose, Delivery: spec.Delivery, Parent: &parent.Authority, ReservedPools: slices.Clone(parent.Capability.ReservedPools), Repositories: []string{row.repo}}
	c.ExecutionHost = awardExecutionHost(chain, sealed, here)
	c.Host = claimant.Capability.Host
	if c.Host == nil {
		cacheScope, err := awardCacheHostTx(ctx, tx, Team(row.team), facts, hostTrusted(chain, facts))
		if err != nil {
			return capability.Capability{}, err
		}
		c.Host = &capability.HostFacts{Kind: facts.HostKind, Fresh: facts.FreshHost, RunnerKind: facts.OIDCKind, CacheScope: cacheScope, OwnerAccountID: facts.OwnerAccount, MachineID: chain[len(chain)-1].principal.Capability.Subject.ID}
	}
	c.Grants = policy.ExecutionGrants(c.Host)
	c.Binding = capability.Binding{Kind: policy.Bindings[0], RunID: row.run, NodeID: row.node, Generation: row.generation, Holder: row.holder, Attempt: 0}
	if row.expiry.Valid {
		deadline := time.Unix(0, row.expiry.Int64).UTC()
		c.Binding.Deadline = &deadline
		c.ExpiresAt = &deadline
	}
	if parent.Capability.ExpiresAt != nil && (c.ExpiresAt == nil || parent.Capability.ExpiresAt.Before(*c.ExpiresAt)) {
		c.ExpiresAt = parent.Capability.ExpiresAt
	}
	if c.ExpiresAt == nil && !here && parent.Capability.Subject.Kind != capability.SubjectLocal && parent.Capability.Purpose != capability.PurposeHere {
		return capability.Capability{}, authorityError(hosterr.Unavailable, "awarded unit deadline is unavailable")
	}
	if here {
		by := time.Unix(0, row.created).UTC().Add(limits.ClaimWindow)
		c.Binding.ClaimBy = &by
		c.Binding.Reservation = "here:" + row.run
		if row.expiry.Valid {
			expiry := time.Unix(0, row.expiry.Int64).UTC().Add(limits.ClaimWindow)
			c.ExpiresAt = &expiry
			if parent.Capability.ExpiresAt != nil && parent.Capability.ExpiresAt.Before(expiry) {
				c.ExpiresAt = parent.Capability.ExpiresAt
			}
		}
	}
	if spec.Unit == capability.UnitEval {
		unit, _ := decodeAwardUnit(spec.Unit, spec.UnitID)
		c.Binding.Generation = unit.SourceGeneration
		c.Binding.Expansion = &capability.LeaseRef{Kind: spec.Unit, ID: spec.UnitID, Generation: row.generation, Holder: row.holder}
	}
	if cloudLauncher {
		if _, err := lockLedgerTx(ctx, tx, Team(row.team)); err != nil {
			return capability.Capability{}, err
		}
		standing, err := trustStandingTx(ctx, tx, Team(row.team), tx.now(ctx))
		if err != nil {
			return capability.Capability{}, err
		}
		if standing.MaxJobDuration > 0 {
			began := tx.now(ctx)
			if c.Unit == capability.UnitNode {
				if began, err = cloudJobBeganTx(ctx, tx, row.team, row.run, row.node, began); err != nil {
					return capability.Capability{}, err
				}
			}
			deadline := began.Add(standing.MaxJobDuration)
			if !deadline.After(tx.now(ctx)) {
				var attempt int64
				if err := tx.QueryRowContext(ctx, `SELECT attempt FROM nodes WHERE team=? AND run_id=? AND node_id=?`, row.team, row.run, row.node).Scan(&attempt); err != nil {
					return capability.Capability{}, err
				}
				return capability.Capability{}, &JobDurationLimitError{RunID: row.run, NodeID: row.node, Tier: standing.Tier, Limit: standing.MaxJobDuration, Elapsed: tx.now(ctx).Sub(began), Started: attempt > 0}
			}

			if c.ExpiresAt == nil || deadline.Before(*c.ExpiresAt) {
				c.Binding.Deadline = &deadline
				c.ExpiresAt = &deadline
			}
		}
	}
	if c.Children, err = awardChildrenTx(ctx, tx, row, spec.Unit); err != nil {
		return capability.Capability{}, err
	}
	if c.Data, err = awardDataScope(row, sealed, c, c.Host.CacheScope); err != nil {
		return capability.Capability{}, err
	}
	if spec.Delivery == capability.DeliveryBootstrap {
		c.Grants = slices.Clone(capability.BootstrapGrants())
	}
	reservation, err := newCreditID("award")
	if err != nil {
		return capability.Capability{}, err
	}
	start, executor := capability.BillingAtAward, facts.ExecutorClass
	if cloudLauncher {
		start = capability.BillingAtStart
	}
	if here {
		executor = tierHere
	}

	c.RootMetered = meteredPlacement(claimant.Capability, parent.Capability)
	c.Billing = &capability.BillingProvenance{PayerTeam: row.team, Metered: c.RootMetered, ExecutorClass: executor, ReservationID: reservation, Start: start, Unit: billingUnitKind(spec.Unit)}
	return c, nil
}

// JobDurationLimitError refuses a Cloud job award once the job's standing duration
// limit has passed since its first Cloud award. Claiming fails the job with it.
type JobDurationLimitError struct {
	RunID, NodeID  string
	Tier           string
	Limit, Elapsed time.Duration
	Started        bool
}

func (e *JobDurationLimitError) Error() string {
	if !e.Started {
		return fmt.Sprintf("job never started within the %s standing job duration limit of %s, first awarded %s ago: no usable Sparkwing Cloud capacity started it; run it again, or contact support@sparkwing.dev if Cloud jobs keep waiting", e.Tier, e.Limit, e.Elapsed)
	}
	return fmt.Sprintf("%s standing job duration limit is %s, current elapsed time is %s; split the work into shorter jobs or contact support@sparkwing.dev for higher standing or a duration override", e.Tier, e.Limit, e.Elapsed)
}

// Unwrap keeps the refusal a bad request for callers that only map API errors.
func (e *JobDurationLimitError) Unwrap() error {
	return authorityError(apierr.BadRequest, e.Error())
}

func cloudJobBeganTx(ctx context.Context, tx *storeTx, team, run, node string, now time.Time) (time.Time, error) {
	var awarded sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MIN(awarded_at) FROM billing_awards WHERE team=? AND run_id=? AND node_id=? AND unit_kind=? AND executor_class='cloud'`, team, run, node, capability.UnitNode).Scan(&awarded); err != nil {
		return time.Time{}, err
	}
	if awarded.Valid {
		return time.Unix(0, awarded.Int64), nil
	}
	return now, nil
}

// safety: awardCacheHostTx returns the host scope of a host that serves many jobs, or "" (the shared
// scope) for a fresh host or a trusted host of a high-trust team. An untrusted host never writes the
// shared scope, so a counted pass never restores bytes it wrote, whatever high_trust says.
func awardCacheHostTx(ctx context.Context, tx *storeTx, team Team, facts claimantFacts, trusted bool) (string, error) {
	if facts.FreshHost {
		return "", nil
	}
	if trusted {
		var highTrust bool
		if err := tx.QueryRowContext(ctx, `SELECT high_trust FROM teams WHERE name=?`, team).Scan(&highTrust); err != nil || highTrust {
			return "", err
		}
	}
	sum := sha256.Sum256([]byte(facts.Host))
	return hostWriterPrefix + hex.EncodeToString(sum[:8]), nil
}

func awardDataScope(row awardRow, sealed runspec.SealedRequest, c capability.Capability, host string) (*capability.DataScope, error) {
	facts, err := runRefFacts(sealed, host)
	if err != nil {
		return nil, err
	}
	repo := sealed.Provenance.ProvenRepository()
	if repo == "" {
		// safety: unproven work keeps its own data namespace without repository cache fallbacks.
		repo = sealed.Request.Git.Repository.Key
	}
	var writerDefault string
	if c.Unit == capability.UnitNode && row.runSpec != nil {
		var spec struct {
			Resolved struct {
				DefaultBranch runspec.Optional[string] `json:"default_branch"`
			} `json:"resolved"`
		}
		if err := json.Unmarshal(row.runSpec, &spec); err != nil {
			return nil, err
		}
		writerDefault = writerDefaultScope(sealed.Provenance, facts.Scope, spec.Resolved.DefaultBranch.Value)
	}
	scope := &capability.DataScope{Use: capability.DataClaim, RepositoryKey: string(repo), WriteRef: facts.Scope.CapabilityScope(), ReadRefs: readScopes(facts, writerDefault), RunID: row.run, NodeID: row.node, Attempt: row.attempt, Generation: c.Binding.Generation}
	if c.Unit == capability.UnitNode {
		scope.Attempt = 0
	}
	if c.Unit == capability.UnitEval {
		scope.Use = capability.DataExpansion
		scope.WriteRef = ""
	}
	return scope, nil
}

// awardChildrenTx seals the accepted plan's execution authority without widening
// the claim's authority to read its own repository, secrets or data.
func awardChildrenTx(ctx context.Context, tx *storeTx, row awardRow, unit capability.UnitKind) ([]nodewire.ChildPipeline, error) {
	if unit != capability.UnitNode {
		return nil, nil
	}
	var spec nodewire.JobSpec
	if err := json.Unmarshal(row.spec, &spec); err != nil {
		return nil, err
	}
	var children []nodewire.ChildPipeline
	var covered []string
	coverageLoaded := false
	for _, child := range spec.Children {
		if child.Repository == "" {
			child.Repository = row.repo
		}
		if child.Repository != row.repo {
			var allowed bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (
    SELECT 1 FROM repos WHERE team=? AND repo_key=?
    UNION ALL SELECT 1 FROM github_runner_bindings WHERE team=? AND repo_key=?
   )`, row.team, child.Repository, row.team, child.Repository).Scan(&allowed)
			if err != nil {
				return nil, err
			}

			if !allowed && strings.HasPrefix(child.Repository, "gh:") {
				if !coverageLoaded {
					covered, err = childAppRepositoriesTx(ctx, tx, Team(row.team))
					if err != nil {
						return nil, err
					}
					coverageLoaded = true
				}
				allowed = slices.Contains(covered, child.Repository)
			}
			if !allowed {
				continue
			}
		}
		if !slices.Contains(children, child) {
			children = append(children, child)
		}
	}
	return children, nil
}

// childRepositoryCoverage is the provider portion of the installed intake policy.
// Installation bindings come from the award transaction, never from a job's request.
type childRepositoryCoverage interface {
	CoveredChildRepositories(context.Context, []GitHubAppInstallation) ([]string, error)
}

func childAppRepositoriesTx(ctx context.Context, tx *storeTx, team Team) ([]string, error) {
	provider, ok := tx.store.intakePolicy.(childRepositoryCoverage)
	if !ok {
		return nil, nil
	}
	rows, err := tx.queryContext(ctx, `SELECT `+githubAppInstallationCols+` FROM github_app_installations WHERE team=? AND suspended=0`+tx.forShare(), team)
	if err != nil {
		return nil, err
	}
	installations, err := scanGitHubAppInstallations(rows)
	if err != nil {
		return nil, err
	}
	return provider.CoveredChildRepositories(ctx, installations)
}

func exchangeCapabilityTx(ctx context.Context, tx *storeTx, spec capability.ExchangeSpec) (capability.Capability, error) {
	ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: spec.BootstrapPrefix}
	if err := tx.operator.lockAuthorityTx(ctx, tx, []capability.AuthorityRef{ref}, ref.ID); err != nil {
		return capability.Capability{}, err
	}
	p, err := tx.ResolveAuthority(ctx, ref)
	if err != nil {
		return capability.Capability{}, err
	}
	c := p.Capability
	if c.Delivery != capability.DeliveryBootstrap || c.Parent == nil || !slices.Contains(c.Grants, capability.ClaimExchange) {
		return capability.Capability{}, authorityError(hosterr.Forbidden, "authority is not an exchangeable bootstrap")
	}
	var now time.Time
	var row awardRow
	award := capability.AwardSpec{Unit: c.Unit, UnitID: c.UnitID}
	if tx.store.usesPostgresClock() {
		row, err = tx.operator.loadAwardRowAtTx(ctx, tx, award, &now)
	} else {
		row, err = tx.operator.loadAwardRowTx(ctx, tx, award)
	}
	if err != nil {
		return capability.Capability{}, err
	}
	generation := c.Binding.Generation
	if c.Binding.Expansion != nil {
		generation = c.Binding.Expansion.Generation
	}
	if row.prefix != spec.BootstrapPrefix || row.holder != c.Binding.Holder || row.generation != generation || !row.lease.Valid {
		return capability.Capability{}, authorityError(hosterr.LockHeld, "bootstrap unit fence has ended")
	}
	if now.IsZero() {
		now = tx.now(ctx)
	}
	if row.lease.Int64 <= now.UnixNano() {
		return capability.Capability{}, authorityError(hosterr.LockHeld, "bootstrap unit fence has ended")
	}
	policy, ok := awardPolicy(c.Purpose)
	if !ok {
		return capability.Capability{}, authorityError(hosterr.IntegrityFailure, "unknown bootstrap purpose")
	}
	c.Issuance = capability.Exchange
	c.Delivery = capability.DeliveryDirect
	c.Grants = policy.ExecutionGrants(c.Host)
	c.RevokedAt = nil
	return c, nil
}

func bindExchangedUnitTx(ctx context.Context, tx *storeTx, c capability.Capability, bootstrap string) error {
	var result sql.Result
	var err error
	tx.noteRunChange(Team(c.Team), c.Binding.RunID)
	switch c.Unit {
	case capability.UnitTrigger, capability.UnitPlan:
		result, err = tx.execContext(ctx, "UPDATE triggers SET capability_prefix = ? WHERE team = ? AND id = ? AND capability_prefix = ? AND generation = ?", c.Prefix, c.Team, c.Binding.RunID, bootstrap, c.Binding.Generation)
	case capability.UnitNode:
		result, err = tx.execContext(ctx, "UPDATE nodes SET capability_prefix = ? WHERE team = ? AND run_id = ? AND node_id = ? AND capability_prefix = ? AND generation = ?", c.Prefix, c.Team, c.Binding.RunID, c.Binding.NodeID, bootstrap, c.Binding.Generation)
	case capability.UnitEval:
		result, err = tx.execContext(ctx, "UPDATE eval_units SET capability_prefix = ? WHERE team = ? AND run_id = ? AND source_node_id = ? AND source_generation = ? AND capability_prefix = ? AND generation = ?", c.Prefix, c.Team, c.Binding.RunID, c.Binding.NodeID, c.Binding.Generation, bootstrap, c.Binding.Expansion.Generation)
	default:
		return authorityError(apierr.BadRequest, "unknown exchange unit")
	}
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return authorityError(hosterr.LockHeld, "bootstrap claim changed during exchange")
	}
	return nil
}

func persistIssuedCapabilityTx(ctx context.Context, tx *storeTx, c capability.Capability, seed string, omission *NodeStartupOmission, provision ...*capability.ProvisionSpec) (capability.Issued, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return capability.Issued{}, err
	}
	prefix := capability.ControllerPrefix
	if c.Audience == capability.NodeHost {
		prefix = capability.NodeHostPrefix
	}
	raw := prefix + base64.RawURLEncoding.EncodeToString(secret[:])
	if seed != "" {
		raw = seed
	}
	c.Prefix = raw[:CredentialPrefixLength]
	c.Digest = sha256.Sum256([]byte(raw))
	c.IssuedAt = tx.now(ctx)
	c.CredentialEpoch = tx.store.credentialEpoch
	var origin *CapabilityOrigin
	if len(provision) > 0 && provision[0] != nil {
		origin = &CapabilityOrigin{Kind: provision[0].Kind, RegistrationID: provision[0].RegistrationID, Personal: provision[0].Personal, Platform: provision[0].Platform}
		if origin.Kind == capability.ProvisionMachine {
			origin.AllowedLabels = match.SelfAsserted(provision[0].AllowedLabels)
		}
		var err error
		origin.Requirement, err = provisionRequirementTx(ctx, tx, *provision[0])
		if err != nil {
			return capability.Issued{}, err
		}
	}
	if len(provision) > 0 && provision[0] != nil && provision[0].Kind == capability.ProvisionActions {
		if err := consumeActionsExchangeTx(ctx, tx, *provision[0]); err != nil {
			return capability.Issued{}, err
		}
	}
	if err := tx.operator.persistCapabilityTx(ctx, tx, c, origin, omission); err != nil {
		return capability.Issued{}, err
	}
	if _, err := tx.execContext(ctx, "UPDATE capabilities SET here_proof_public_key=? WHERE prefix=? AND COALESCE(team,'')=?", capability.HereProofPublicKey(raw), c.Prefix, c.Team); err != nil {
		return capability.Issued{}, err
	}
	return capability.Issued{Raw: raw, Capability: c}, nil
}
