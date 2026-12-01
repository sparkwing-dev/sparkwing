package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

func resolveMatchingInputsTx(ctx context.Context, tx *storeTx, request UnitDemand, unit UnitRef) (match.Profile, match.Demand, error) {
	return readMatchingInputsTx(ctx, tx, request, unit, true)
}

// perf: matchingRun memoizes run-level matching reads that a snapshot's per-node placement would repeat per node.
// safety: only read-only snapshot transactions reuse it, so no write in the same transaction can stale it.
type matchingRun struct {
	chain   []authorityNode
	here    bool
	profile match.Profile
	team    string
	display string
	request runspec.SealedRequest
	spec    *claimSpec
	err     error
}

type matchingRunKey struct{ prefix, run string }

func readMatchingRunTx(ctx context.Context, tx *storeTx, prefix, runID string, lock bool) *matchingRun {
	key := matchingRunKey{prefix, runID}
	memo := !lock && tx.snapshotRead
	if memo {
		if cached, ok := tx.matchingRuns[key]; ok {
			return cached
		}
	}
	run := tx.operator.loadMatchingRunTx(ctx, tx, prefix, runID, lock)
	if memo {
		if tx.matchingRuns == nil {
			tx.matchingRuns = map[matchingRunKey]*matchingRun{}
		}
		tx.matchingRuns[key] = run
	}
	return run
}

func (op *Operator) loadMatchingRunTx(ctx context.Context, tx *storeTx, prefix, runID string, lock bool) *matchingRun {
	run := &matchingRun{}
	chain, err := authorityChainTx(ctx, tx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, lock)
	if err != nil {
		run.err = err
		return run
	}
	run.chain = chain
	p := chain[0].principal
	for _, ancestor := range chain {
		if ancestor.principal.Capability.Purpose == capability.PurposeHere && ancestor.principal.Capability.Binding.RunID == runID {
			run.here = true
		}
	}
	if tx.store.claimProfiles != nil {
		run.profile, err = tx.store.claimProfiles.ResolveClaimProfile(ctx, p)
		if err != nil {
			run.err = err
			return run
		}
	}
	run.profile = authenticatedClaimProfile(p.Capability, run.profile, run.here)
	var repo, display string
	var requestBody, specBody []byte
	err = tx.QueryRowContext(ctx, `SELECT team,repo_key,repo_display,request_json,COALESCE(claim_spec_json,spec_json) FROM runs WHERE id=?`, runID).Scan(&run.team, &repo, &display, &requestBody, &specBody)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !capability.CloudLauncher(p.Capability) && p.Capability.Team != run.team {
		run.err = bindingRefusal()
		return run
	}
	if err != nil {
		run.err = err
		return run
	}
	if run.err = json.Unmarshal(requestBody, &run.request); run.err != nil {
		return run
	}
	if display == "" {
		display = run.request.Request.Git.Repository.Display
	}
	run.display = display
	if run.err = checkRepositoryClaimScope(chain, capability.RepositoryIdentity{Key: repo, Display: display}); run.err != nil {
		return run
	}
	if run.err = checkPushClaimScope(ctx, tx, chain, repo, run.request.Provenance); run.err != nil {
		return run
	}
	if run.err = checkPersonalMachineTx(ctx, tx, chain, runID); run.err != nil {
		return run
	}
	if len(specBody) > 0 {
		run.spec = &claimSpec{}
		run.err = json.Unmarshal(specBody, run.spec)
	}
	return run
}

func readMatchingInputsTx(ctx context.Context, tx *storeTx, request UnitDemand, unit UnitRef, lock bool) (match.Profile, match.Demand, error) {
	run := readMatchingRunTx(ctx, tx, request.CapabilityPrefix, string(unit.RunID), lock)
	profile := run.profile
	profile.Labels, profile.OS, profile.Arch = slices.Clone(request.Labels), request.OS, request.Arch
	for _, node := range run.chain {
		if push := node.principal.Capability.Binding.Push; push != nil && push.Receipt != "" {
			profile.Labels = nil
			profile.OS = actionsImageOS(push.RunnerImage)
		}
	}
	if profile.Class == match.ClassCloud {
		for _, size := range match.CloudSizes() {
			profile.Labels = append(profile.Labels, size.Label)
		}
	}

	if run.err != nil {
		return profile, match.Demand{}, run.err
	}
	chain, here, team, display, requestSeal := run.chain, run.here, run.team, run.display, run.request
	if err := checkRunnerLabelsTx(ctx, tx, chain, request.Labels); err != nil {
		return profile, match.Demand{}, err
	}
	var err error
	if requestSeal.Request.Burst != nil {
		if err := checkBurstClaimantTx(ctx, tx, Team(team), chain, unit); err != nil {
			return profile, match.Demand{}, err
		}
	}
	for _, node := range chain {
		push := node.principal.Capability.Binding.Push
		if push != nil && push.Receipt != "" {
			q := claimSQL{dialect: tx.dialect}
			raw, err := q.jsonParam(push)
			if err != nil {
				return profile, match.Demand{}, err
			}
			query := `SELECT ` + q.actionsReceiptScopeSQL("w.push", "w") + ` FROM (SELECT ` + raw + ` AS push,` + q.param(team) + ` AS team,` + q.param(string(unit.RunID)) + ` AS run_id,` + q.param(string(unit.NodeID)) + ` AS node_id,` + q.param(string(unit.Kind)) + ` AS kind) w`
			var ok bool
			if err := tx.QueryRowContext(ctx, query, q.args...).Scan(&ok); err != nil {
				return profile, match.Demand{}, err
			}
			if !ok {
				return profile, match.Demand{}, bindingRefusal()
			}
		}
	}
	options := requestSeal.Request.Options
	if options.Runner.Value.Kind == runspec.RunnerHere && !here && (requestSeal.Request.Burst == nil || unit.Kind != capability.UnitNode) {
		return profile, match.Demand{}, authorityError(hosterr.Forbidden, "work is reserved for its here claimant")
	}
	if sealed := run.spec; sealed != nil {
		if (unit.Kind == capability.UnitNode || unit.Kind == capability.UnitEval) && guardRefusal(sealed.Resolved.Guards) != "" {
			return profile, match.Demand{}, authorityError(hosterr.Forbidden, "run guard refused execution")
		}
		options.Requires.Value = nil
		if resolved := sealed.Resolved.Settings.Options; resolved != nil {
			options.Requires.Value = resolved.Requires.Value
		}
	}
	demand := match.Demand{Selector: slices.Clone(options.Requires.Value), Trigger: unit.Kind == capability.UnitTrigger || unit.Kind == capability.UnitPlan, Repo: &match.Repository{URL: display}}
	if demand.Repo.URL == "" {
		demand.Repo.URL = requestSeal.Request.Git.Repository.Display
	}
	if unit.Kind == capability.UnitNode {
		var body []byte
		if err = tx.QueryRowContext(ctx, `SELECT execution_json FROM nodes WHERE team=? AND run_id=? AND node_id=?`, team, unit.RunID, unit.NodeID).Scan(&body); err != nil {
			return profile, demand, err
		}
		var execution runspec.JobExecutionSettings
		if err = json.Unmarshal(body, &execution); err != nil {
			return profile, demand, err
		}
		demand.Selector = slices.Clone(execution.Requires.Value)
	}
	if demand.AllowedPools, err = unitPoolsTx(ctx, tx, Team(team), string(unit.RunID), unit.Kind, string(unit.NodeID), profile.ReservedPools); err != nil {
		return profile, demand, err
	}
	switch selected := requestSeal.Request.Options.Runner.Value; selected.Kind {
	case runspec.RunnerName:
		if selected.Value == "" {
			return profile, demand, authorityError(hosterr.IntegrityFailure, "sealed runner name is empty")
		}
		if profile.Name != selected.Value {
			return profile, demand, authorityError(hosterr.Forbidden, "work selects another runner")
		}
	case runspec.RunnerActions:
		if (unit.Kind == capability.UnitTrigger || unit.Kind == capability.UnitPlan) && !slices.ContainsFunc(chain, func(node authorityNode) bool { return node.principal.Capability.Binding.Kind == capability.BindingPush }) {
			return profile, demand, authorityError(hosterr.Forbidden, "work is reserved for a GitHub Actions runner")
		}
	case runspec.RunnerLabel:
		if selected.Value == "" {
			return profile, demand, authorityError(hosterr.IntegrityFailure, "sealed runner label is empty")
		}
		demand.Selector = append(demand.Selector, selected.Value)
	}
	if rankedUnit(requestSeal.Request, demand) {
		_, err = claimRankTx(ctx, tx, Team(team), chain, requestSeal.Request)
	}
	return profile, demand, err
}

func authenticatedClaimProfile(c capability.Capability, profile match.Profile, here bool) match.Profile {
	profile.Name, profile.ReservedPools, profile.Class = c.Subject.ID, slices.Clone(c.ReservedPools), ""
	switch {
	case capability.CloudLauncher(c):
		profile.Class, profile.Location = match.ClassCloud, TierCloud
	case here || c.Subject.Kind == capability.SubjectLocal:
		profile.Class, profile.Location = match.ClassCoordinator, "local"
	case c.Subject.Kind == capability.SubjectMachine:
		profile.Class = match.ClassAgent
	}
	return profile
}

func checkRepositoryClaimScope(chain []authorityNode, repository capability.RepositoryIdentity) error {
	for _, ancestor := range chain {
		if !capability.RepositoryAllowed(ancestor.principal.Capability.Repositories, repository) {
			return authorityError(hosterr.Forbidden, "claimant repository scope excludes work")
		}
	}
	return nil
}

func checkPushClaimScope(ctx context.Context, tx *storeTx, chain []authorityNode, repo string, provenance runspec.Provenance) error {
	for _, node := range chain {
		binding := node.principal.Capability.Binding
		if binding.Kind != capability.BindingPush {
			continue
		}
		q := claimSQL{dialect: tx.dialect}
		p, err := q.jsonParam(provenance)
		if err != nil {
			return err
		}
		push, err := q.jsonParam(binding.Push)
		if err != nil {
			return err
		}
		query := `SELECT CASE WHEN ` + q.pushScopeMatches("c.provenance", "c.push", "c.repo") + ` THEN 1 ELSE 0 END FROM (SELECT ` + p + ` AS provenance,` + push + ` AS push,` + q.param(repo) + ` AS repo) c`
		var matches int
		if err := tx.QueryRowContext(ctx, query, q.args...).Scan(&matches); err != nil {
			return err
		}
		if matches != 1 {
			return authorityError(hosterr.Forbidden, "work is outside the Actions push scope")
		}
	}
	return nil
}

func launcherClaimant(c capability.Capability) bool {
	return capability.Launcher(c)
}

func selfClaimNodeTx(ctx context.Context, tx *storeTx, team Team, actor runstate.Actor, ref runspec.NodeRef) (UnitClaim, error) {
	if err := checkOwnerTx(ctx, tx, team, actor, string(ref.RunID)); err != nil {
		return UnitClaim{}, err
	}
	p, err := resolveTeamAuthorityTx(ctx, tx, team, actor.Authority, sameTeam)
	if err != nil {
		return UnitClaim{}, err
	}
	demand, err := ownerClaimDemandTx(ctx, tx, p)
	if err != nil {
		return UnitClaim{}, err
	}
	claim, err := tx.operator.claimUnitTx(ctx, tx, demand, claimHead{Unit: UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}})
	if err != nil {
		return UnitClaim{}, err
	}
	tx.noteRunChange(team, string(ref.RunID))
	result, err := tx.execContext(ctx, `UPDATE nodes SET owner_capability_prefix=? WHERE team=? AND run_id=? AND node_id=? AND capability_prefix=? AND generation=?`, actor.CapabilityPrefix, team, ref.RunID, ref.NodeID, claim.Award.CapabilityPrefix, claim.Award.Generation)
	if err != nil {
		return UnitClaim{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return UnitClaim{}, err
	}
	if count != 1 {
		return UnitClaim{}, holderRefusal()
	}
	return claim, nil
}
