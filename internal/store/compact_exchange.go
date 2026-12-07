package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func prepareCompactExchange(team Team, runID string, spec runspec.Spec, plan nodewire.PlanDoc, rawSpec, rawPlan []byte) ([]byte, runspec.Hash, [][]byte, error) {
	if spec.Request.RunID != runID || spec.Request.Request.Lineage.RetryOf != "" || len(plan.Jobs) == 0 {
		return nil, "", nil, nil
	}
	rawRequest, err := json.Marshal(spec.Request)
	if err != nil {
		return nil, "", nil, err
	}
	if !rawDocumentsEligibleForOmission(team, runID, "", rawRequest, rawSpec, rawPlan, string(spec.Request.Hash), string(spec.Hash), string(spec.PlanHash)) {
		return nil, "", nil, nil
	}
	identifiers := map[string]struct{}{}
	add := func(name, _ string) error { identifiers[name] = struct{}{}; return nil }
	if err := nodeproto.VisitPlanIdentifiers(plan, add); err != nil {
		return nil, "", nil, err
	}
	if err := settings.VisitDeclarationIdentifiers(spec.Declarations, add); err != nil {
		return nil, "", nil, err
	}
	if err := settings.VisitExecutionIdentifiers(spec.Resolved.Settings, add); err != nil {
		return nil, "", nil, err
	}
	shared := runspec.JobSealShared(spec, plan, slices.Sorted(maps.Keys(identifiers)))
	sharedHash, err := runspec.CanonicalHash(shared)
	if err != nil {
		return nil, "", nil, err
	}
	digests := make([]runspec.Hash, len(plan.Jobs))
	for i, job := range plan.Jobs {
		execution, ok := spec.Resolved.Settings.Jobs[job.ID]
		if !ok {
			return nil, "", nil, errors.New("job has no resolved execution settings")
		}
		digests[i], err = runspec.HostedJobDigest(runID, sharedHash, job, execution)
		if err != nil {
			return nil, "", nil, err
		}
	}
	root, proofs, err := runspec.BuildHostedJobSeals(digests)
	if err != nil {
		return nil, "", nil, err
	}
	encoded := make([][]byte, len(proofs))
	for i := range proofs {
		encoded[i], err = json.Marshal(proofs[i])
		if err != nil {
			return nil, "", nil, err
		}
	}
	rawShared, err := json.Marshal(shared)
	return rawShared, root, encoded, err
}

// ReadCompactExchangeDocuments selects the common projection and the awarded job's proof.
func (t *Tenant) ReadCompactExchangeDocuments(ctx context.Context, ref runspec.NodeRef, prefix string) (ClaimRunDocuments, *runspec.JobSeal, error) {
	var docs ClaimRunDocuments
	if t.s.dialect != DialectPostgres {
		return docs, nil, nil
	}
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return docs, nil, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginTx.
	record, err := tx.operator.loadCapabilityRecordTx(ctx, tx, prefix)
	if err != nil {
		return docs, nil, err
	}
	held := record.StartupOmission
	if held == nil || held.Team != t.team || held.RunID != string(ref.RunID) || held.NodeID != string(ref.NodeID) {
		return docs, nil, nil
	}
	var shared, proof []byte
	var root runspec.Hash
	err = tx.QueryRowContext(ctx, `SELECT r.compact_exchange_json,r.compact_exchange_root,n.compact_exchange_seal
 FROM runs r JOIN nodes n ON n.team=r.team AND n.run_id=r.id
 WHERE r.team=? AND r.id=? AND n.node_id=? AND r.cancel_requested_at IS NULL AND r.finished_at IS NULL
 AND r.request_hash=? AND r.spec_hash=? AND r.plan_hash=? AND r.plan_accepted_generation=?`,
		t.team, ref.RunID, ref.NodeID, held.Identity.RequestHash, held.Identity.SpecHash, held.Identity.PlanHash, held.Identity.Generation).Scan(&shared, &root, &proof)
	if errors.Is(err, sql.ErrNoRows) || err == nil && root == "" && len(shared) == 0 {
		return docs, nil, nil
	}
	if err != nil {
		return docs, nil, err
	}
	var part runspec.JobSealContent
	var seal runspec.JobSeal
	if err := json.Unmarshal(shared, &part); err != nil {
		return docs, nil, persistedRunError(err)
	}
	if err := json.Unmarshal(proof, &seal); err != nil {
		return docs, nil, persistedRunError(err)
	}
	node, err := readNodeTx(ctx, tx, t.team, ref)
	if err != nil {
		return docs, nil, err
	}
	var job nodewire.JobSpec
	if err := json.Unmarshal(node.Spec, &job); err != nil {
		return docs, nil, persistedRunError(err)
	}
	part.Spec.Resolved.Settings.Jobs = map[string]runspec.JobExecutionSettings{string(ref.NodeID): node.Execution}
	part.Plan.Jobs = []nodewire.JobSpec{job}
	seal.Identifiers = part.Identifiers
	if err := runspec.VerifyHostedJobSeal(string(ref.RunID), string(ref.NodeID), root, part.Spec, part.Plan, seal); err != nil {
		return docs, nil, authorityError(hosterr.IntegrityFailure, err.Error())
	}
	docs = ClaimRunDocuments{Request: part.Spec.Request, Spec: &part.Spec, PlanHash: string(part.Spec.PlanHash), AcceptedGeneration: held.Identity.Generation}
	docs.Plan, err = json.Marshal(part.Plan)
	return docs, &seal, err
}

func compactStartupOmissionTx(ctx context.Context, tx *storeTx, c capability.Capability) (*NodeStartupOmission, error) {
	binding := c.Binding
	identity := AcceptedDocumentsIdentity{RunID: binding.RunID}
	err := tx.QueryRowContext(ctx, `SELECT r.request_hash,r.spec_hash,r.plan_hash,r.plan_accepted_generation
 FROM runs r JOIN nodes n ON n.team=r.team AND n.run_id=r.id
 WHERE r.team=? AND r.id=? AND n.node_id=? AND r.compact_exchange_root<>''
 AND r.retry_of='' AND n.compact_exchange_seal IS NOT NULL AND r.cancel_requested_at IS NULL AND r.finished_at IS NULL`,
		c.Team, binding.RunID, binding.NodeID).Scan(&identity.RequestHash, &identity.SpecHash, &identity.PlanHash, &identity.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	result := NodeStartupOmission{Team: Team(c.Team), RunID: binding.RunID, NodeID: binding.NodeID, Generation: binding.Generation, Attempt: binding.Attempt, Identity: identity}
	if !validNodeStartupOmission(c, result) {
		return nil, nil
	}
	return &result, nil
}
