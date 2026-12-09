package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type blobReadCandidate struct {
	kind                                        blob.Kind
	name, pipeline, repo, ref, run, node, scope string
	attempt, generation                         int64
	source                                      blob.UploadIdentity
	digest                                      blob.Digest
	facts                                       blob.RefFacts
}

const blobReadCandidateColumns = `b.kind,b.name,b.pipeline,b.repo_key,b.ref_scope,COALESCE(b.run_id,''),COALESCE(b.node_id,''),COALESCE(b.attempt,0),COALESCE(b.generation,0),b.source_identity_json,b.ref_facts_json,b.scope,b.digest`

func scanBlobReadCandidate(row rowScanner) (blobReadCandidate, error) {
	var c blobReadCandidate
	var source, facts []byte
	if err := row.Scan(&c.kind, &c.name, &c.pipeline, &c.repo, &c.ref, &c.run, &c.node, &c.attempt, &c.generation, &source, &facts, &c.scope, &c.digest); err != nil {
		return c, err
	}
	if err := json.Unmarshal(source, &c.source); err != nil {
		return c, err
	}
	if err := json.Unmarshal(facts, &c.facts); err != nil {
		return c, err
	}
	return c, nil
}

func blobRecordReadableTx(ctx context.Context, tx *storeTx, a blobActor, key blob.RecordKey, namespace string) error {
	c, err := scanBlobReadCandidate(tx.QueryRowContext(ctx, "SELECT "+blobReadCandidateColumns+" FROM blob_records b WHERE b.team=? AND b.kind=? AND b.scope=? AND b.name=?", key.Team, key.Kind, namespace, key.Name))
	if errors.Is(err, sql.ErrNoRows) {
		return blob.ErrNotFound
	}
	if err != nil {
		return err
	}
	if c.repo != string(key.Scope.Repo) || c.ref != key.Scope.Ref.CapabilityScope() || c.pipeline != key.Scope.Pipeline {
		return blob.ErrDigestNotReadable
	}
	if key.Kind == blob.KindPrepared && (key.Scope.Key != c.run || key.Scope.Job != "" || key.Name != "pipeline") {
		return blob.ErrDigestNotReadable
	}
	if key.Kind == blob.KindMemo && (!c.source.Attempt.Set || c.source.Attempt.Value.NodeID != key.Scope.Job) {
		return blob.ErrDigestNotReadable
	}
	_, allowed, err := blobCandidateEdgeTx(ctx, tx, a, c)
	if err != nil {
		return err
	}
	if !allowed {
		return blob.ErrDigestNotReadable
	}
	return nil
}

func requireBlobMemoTx(ctx context.Context, tx *storeTx, a blobActor) error {
	if !a.authority.Attempt.Set {
		return blob.ErrDigestNotReadable
	}
	id := a.authority.Attempt.Value
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT spec_json FROM nodes WHERE team=? AND run_id=? AND node_id=?", id.Team, id.RunID, id.NodeID).Scan(&raw); err != nil {
		return err
	}
	var spec nodewire.JobSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	if spec.Memo == nil {
		return blob.ErrDigestNotReadable
	}
	return nil
}

const blobReadCandidatesCTE = `WITH input(digest,member_digest) AS (
    VALUES (CAST(? AS TEXT),CAST(? AS TEXT))
), manifests AS (
    SELECT m.team,m.manifest_digest FROM input i
    JOIN blob_members m /* members */ ON m.member_digest=i.member_digest WHERE m.team=?
), candidates AS (
    SELECT b.team,b.kind,b.scope,b.name FROM input i
    JOIN blob_records b /* digest */ ON b.digest=i.digest WHERE b.team=?
    UNION
    SELECT b.team,b.kind,b.scope,b.name FROM input i
    JOIN blob_records b /* manifest */ ON b.manifest_digest=i.digest WHERE b.team=?
    UNION
    SELECT b.team,b.kind,b.scope,b.name FROM manifests m
    JOIN blob_records b /* manifest */ ON b.team=m.team AND b.manifest_digest=m.manifest_digest WHERE b.team=?
    UNION
    SELECT b.team,b.kind,b.scope,b.name FROM manifests m
    JOIN blob_records b /* digest */ ON b.team=m.team AND b.digest=m.manifest_digest AND b.kind='manifest' WHERE b.team=?
)`

const blobReadCandidateRows = ` FROM candidates c
JOIN blob_records b ON (b.team,b.kind,b.scope,b.name)=(c.team,c.kind,c.scope,c.name)
WHERE b.team=? AND b.repo_key=? AND (b.expires_at IS NULL OR b.expires_at>? OR EXISTS(
    SELECT 1 FROM pipeline_success_pins p WHERE p.team=b.team AND p.run_id=b.run_id
))`

const blobReadCandidatesSQL = blobReadCandidatesCTE + ` SELECT ` + blobReadCandidateColumns + blobReadCandidateRows

const blobCandidateNodesSQL = `SELECT ` + nodeReadColumns + `,nodes.run_id
FROM nodes WHERE nodes.team=? AND (nodes.run_id,nodes.node_id) IN (
    SELECT value->>'run_id',value->>'job_id' FROM json_each(?)
)`

const postgresBlobCandidateNodesSQL = `SELECT ` + nodeReadColumns + `,nodes.run_id
FROM nodes WHERE nodes.team=? AND (nodes.run_id,nodes.node_id) IN (
    SELECT value->>'run_id',value->>'job_id' FROM json_array_elements(CAST(? AS JSON))
)`

// perf: SQLite estimates a narrow range as a seek even when statistics suggest all digest keys are equal.
var sqliteBlobReadCandidateIndexes = strings.NewReplacer(
	"JOIN blob_members m /* members */", "CROSS JOIN blob_members m INDEXED BY idx_blob_members_member",
	"JOIN blob_records b /* digest */", "CROSS JOIN blob_records b INDEXED BY idx_blob_records_digest",
	"JOIN blob_records b /* manifest */", "CROSS JOIN blob_records b INDEXED BY idx_blob_records_manifest",
	"JOIN blob_records b ON (b.team", "CROSS JOIN blob_records b ON (b.team",
	"b.digest=i.digest", "b.digest BETWEEN i.digest AND i.digest",
	"b.manifest_digest=i.digest", "b.manifest_digest BETWEEN i.digest AND i.digest",
	"b.digest=m.manifest_digest", "b.digest BETWEEN m.manifest_digest AND m.manifest_digest",
	"b.manifest_digest=m.manifest_digest", "b.manifest_digest BETWEEN m.manifest_digest AND m.manifest_digest",
)

func blobReadCandidatesQuery(dialect Dialect, query string) string {
	if dialect == DialectSQLite {
		return sqliteBlobReadCandidateIndexes.Replace(query)
	}
	return query
}

func blobReadCandidateArgs(team string, digest blob.Digest, repo runspec.RepoKey, now int64) []any {
	return []any{digest, digest, team, team, team, team, team, team, repo, now}
}

func blobReadSetTx(ctx context.Context, tx *storeTx, a blobActor, digest blob.Digest) (blob.ReadSet, error) {
	return blobReadEdgesTx(ctx, tx, a, digest, nil)
}

func firstBlobReadEdgeTx(ctx context.Context, tx *storeTx, a blobActor, digest blob.Digest) (blob.ReadSet, error) {
	if tx.dialect == DialectSQLite && a.source.Kind == blob.UploadJob {
		var spec nodewire.JobSpec
		if json.Unmarshal(a.jobSpec, &spec) == nil {
			return firstJobBlobEdgeTx(ctx, tx, a, digest, spec)
		}
	}
	return blobReadEdgesTx(ctx, tx, a, digest, anyBlobReadEdge)
}

func anyBlobReadEdge(blob.ReadEdge) bool { return true }

func blobReadEdgesTx(ctx context.Context, tx *storeTx, a blobActor, digest blob.Digest, accepts func(blob.ReadEdge) bool) (blob.ReadSet, error) {
	set := blob.ReadSet{Reader: a.authority.Attempt.Value}
	query := blobReadCandidatesQuery(tx.dialect, blobReadCandidatesSQL)
	args := blobReadCandidateArgs(a.capability.Team, digest, a.authority.Repo, tx.now(ctx).UnixNano())
	rows, err := tx.queryContext(ctx, query, args...)
	if err != nil {
		return set, err
	}
	var candidates []blobReadCandidate
	for rows.Next() {
		c, err := scanBlobReadCandidate(rows)
		if err != nil {
			return set, errors.Join(err, rows.Close())
		}
		candidates = append(candidates, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return set, err
	}
	return blobReadCandidateEdgesTx(ctx, tx, a, digest, candidates, accepts)
}

func blobReadCandidateEdgesTx(ctx context.Context, tx *storeTx, a blobActor, digest blob.Digest, candidates []blobReadCandidate, accepts func(blob.ReadEdge) bool) (blob.ReadSet, error) {
	set := blob.ReadSet{Reader: a.authority.Attempt.Value}
	if accepts != nil {
		slices.SortStableFunc(candidates, func(left, right blobReadCandidate) int {
			switch {
			case left.source == a.source && right.source != a.source:
				return -1
			case left.source != a.source && right.source == a.source:
				return 1
			default:
				return 0
			}
		})
	}
	reads := blobCandidateReadsForActor(ctx, tx, a, blobCandidateNodeReader(ctx, tx, Team(a.capability.Team), candidates))
	for _, c := range candidates {
		edge, allowed, err := blobCandidateEdgeWithReadsTx(ctx, tx, a, c, reads)
		if err != nil {
			return set, err
		}
		if !allowed {
			continue
		}
		edge = c.readEdge(a, digest, edge)
		if accepts == nil {
			set.Edges = append(set.Edges, edge)
		} else if accepts(edge) {
			set.Edges = append(set.Edges, edge)
			break
		}
	}
	return set, nil
}

func (c blobReadCandidate) readEdge(a blobActor, digest blob.Digest, edge blob.ReadEdge) blob.ReadEdge {
	edge.Reader = a.authority.Attempt.Value
	edge.Source = c.source.Attempt.Value
	edge.Digest = digest
	edge.Record = blob.RecordKey{Team: a.capability.Team, Kind: c.kind, Name: c.name, Scope: blob.Scope{Repo: runspec.RepoKey(c.repo), Ref: c.facts.Scope, Pipeline: c.pipeline, Job: c.source.Attempt.Value.NodeID}}
	return edge
}

func blobCandidateEdgeTx(ctx context.Context, tx *storeTx, a blobActor, c blobReadCandidate) (blob.ReadEdge, bool, error) {
	reads := blobCandidateReadsForActor(ctx, tx, a, func(ref runspec.NodeRef) (runstate.NodeRow, error) {
		return readNodeTx(ctx, tx, Team(a.capability.Team), ref)
	})
	return blobCandidateEdgeWithReadsTx(ctx, tx, a, c, reads)
}

type blobCandidateDependencies struct {
	nodes map[string]bool
	refs  []nodewire.PipelineReference
}

type blobCandidateReads struct {
	memo         func() error
	approval     func() (bool, error)
	node         func(runspec.NodeRef) (runstate.NodeRow, error)
	dependencies func() (blobCandidateDependencies, error)
	pinnedRun    func(string) (string, error)
}

func blobCandidateReadsForActor(ctx context.Context, tx *storeTx, a blobActor, readNode func(runspec.NodeRef) (runstate.NodeRow, error)) blobCandidateReads {
	reader := a.authority.Attempt.Value
	team := Team(a.capability.Team)
	pins := map[string]string{}
	return blobCandidateReads{
		node: readNode,
		memo: sync.OnceValue(func() error {
			return requireBlobMemoTx(ctx, tx, a)
		}),
		approval: sync.OnceValues(func() (bool, error) {
			return approvalEvaluationReaderTx(ctx, tx, a.capability)
		}),
		dependencies: sync.OnceValues(func() (blobCandidateDependencies, error) {
			nodes, refs, err := blobDependenciesTx(ctx, tx, team, reader.RunID, reader.NodeID)
			return blobCandidateDependencies{nodes, refs}, err
		}),
		pinnedRun: func(pipeline string) (string, error) {
			if run, ok := pins[pipeline]; ok {
				return run, nil
			}
			run, err := latestSuccessPinnedRunTx(ctx, tx, team, pipeline)
			if err == nil {
				pins[pipeline] = run
			}
			return run, err
		},
	}
}

func blobCandidateEdgeWithReadsTx(ctx context.Context, tx *storeTx, a blobActor, c blobReadCandidate, reads blobCandidateReads) (blob.ReadEdge, bool, error) {
	edge := blob.ReadEdge{}
	if c.kind == blob.KindMemo && c.run != "" {
		return edge, false, nil
	}
	if ((c.kind != blob.KindPrepared && c.kind != blob.KindOutput && c.kind != blob.KindManifest) && c.ref != c.facts.Scope.CapabilityScope()) || (c.facts.Scope.Verified && (c.facts.AppDeliveryKey == "" || c.facts.SHA == "")) || (c.facts.DefaultBranchVerified && (!c.facts.Scope.Verified || c.facts.Scope.Ref != c.facts.DefaultBranch)) {
		return edge, false, nil
	}
	scope := a.capability.Data
	if c.kind == blob.KindPrepared {
		edge.Kind = blob.EdgePrepared
		pipeline := a.pipeline
		if c.run != a.source.RunID {
			if c.run != a.request.Lineage.ParentRunID {
				return edge, false, nil
			}
			parent, eligible, err := preparedParentTx(ctx, tx, a)
			if err != nil || !eligible {
				return edge, false, err
			}
			pipeline = parent.Pipeline
		}
		owner := a.source.Kind == blob.UploadOwnerUnit && a.source.Unit.Set && (a.source.Unit.Value.Kind == blob.UploadPlanUnit || a.source.Unit.Value.Kind == blob.UploadTriggerUnit)
		node := a.capability.Unit == capability.UnitNode && a.capability.Binding.Kind == capability.BindingNode && scope.Use == capability.DataClaim && a.capability.Audience == capability.Controller
		eval := a.capability.Unit == capability.UnitEval && a.capability.Binding.Kind == capability.BindingNode && a.capability.Binding.Expansion != nil && scope.Use == capability.DataExpansion && a.capability.Audience == capability.Controller
		return edge, a.capability.Issuance != capability.Delegate && scope.Use != capability.DataRemoteCache && a.capability.Delivery != capability.DeliveryBootstrap && (owner || node || eval) && c.source.RunID == c.run && c.name == "pipeline" && c.pipeline == pipeline && c.facts == a.preparedFacts, nil
	}
	if scope.Use == capability.DataRemoteCache {
		allowed := c.facts.DefaultBranchVerified && slices.Contains(scope.ReadRefs, c.ref) && c.kind != blob.KindBinary && c.kind != blob.KindSourceBundle
		edge.Kind = blob.EdgeMemoScope
		return edge, allowed, nil
	}
	if c.kind == blob.KindSourceBundle && c.source.Kind == blob.UploadSubmission {
		if c.run != a.source.RunID {
			return edge, false, nil
		}
		var raw []byte
		if err := tx.QueryRowContext(ctx, "SELECT request_json FROM runs WHERE team=? AND id=?", a.capability.Team, c.run).Scan(&raw); err != nil {
			return edge, false, err
		}
		var seal runspec.SealedRequest
		if err := json.Unmarshal(raw, &seal); err != nil {
			return edge, false, err
		}
		edge.Kind = blob.EdgeSealedSource
		return edge, seal.Request.Source.BundleDigest.Set && seal.Request.Source.BundleDigest.Value == string(c.digest), nil
	}
	if a.capability.Delivery == capability.DeliveryBootstrap || a.capability.Unit == capability.UnitNode && !a.authority.Attempt.Set {
		return edge, false, nil
	}
	if c.kind == blob.KindBinary || c.kind == blob.KindSourceBundle {
		edge.Kind = blob.EdgeOwnUpload
		return edge, c.source == a.source, nil
	}
	if c.kind == blob.KindMemo || c.kind == blob.KindDepcache {
		allowed := slices.Contains(scope.ReadRefs, c.ref) && (!a.authority.Ref.DefaultBranchVerified || c.facts.DefaultBranchVerified)
		if c.ref != a.authority.Ref.Scope.CapabilityScope() {
			verifiedDefault := c.facts.DefaultBranchVerified && c.facts.Scope.Ref == a.authority.Ref.DefaultBranch
			verifiedBase := c.kind == blob.KindDepcache && a.authority.Ref.PullRequestBase.Set && c.facts.Scope.Ref == a.authority.Ref.PullRequestBase.Value
			writer, ok := blob.WriterDefault(a.authority.Ref.Scope, scope.ReadRefs)
			writerDefault := ok && c.facts.Scope == writer
			allowed = allowed && (c.facts.Scope.Verified && (verifiedDefault || verifiedBase) || writerDefault)
		}
		if c.kind == blob.KindMemo {
			allowed = allowed && c.pipeline == a.pipeline && a.authority.Attempt.Set && c.source.Attempt.Value.NodeID == a.authority.Attempt.Value.NodeID
			if allowed {
				if err := reads.memo(); errors.Is(err, blob.ErrDigestNotReadable) {
					return edge, false, nil
				} else if err != nil {
					return edge, false, err
				}
			}
		}
		edge.Kind = blob.EdgeMemoScope
		return edge, allowed, nil
	}
	if a.source.Kind == blob.UploadOwnerUnit && (a.capability.Unit == capability.UnitTrigger || a.capability.Unit == capability.UnitPlan) {
		if c.run != a.source.RunID {
			return edge, false, nil
		}
		selected, err := blobCandidateSelected(a.capability.Team, c, reads.node)
		edge.Kind = blob.EdgeDependency
		return edge, selected, err
	}
	if source := a.source.Unit.Value.Source; a.source.Kind == blob.UploadOwnerUnit && a.capability.Unit == capability.UnitEval && source.Set {
		edge.Kind = blob.EdgeDependency
		if c.kind == blob.KindOutput && c.run == source.Value.RunID && c.node == source.Value.NodeID && c.attempt == source.Value.Attempt && c.generation == source.Value.Generation {
			return edge, true, nil
		}
		approval, err := reads.approval()
		if err != nil {
			return edge, false, err
		}
		if !approval || c.kind != blob.KindOutput || c.run != source.Value.RunID {
			return edge, false, nil
		}
		selected, err := blobCandidateSelected(a.capability.Team, c, reads.node)
		if err != nil || !selected {
			return edge, false, err
		}
		err = bindingDeclaredReadTx(ctx, tx, a.capability, capability.Target{Team: a.capability.Team, RunID: c.run, NodeID: c.node, SourceGeneration: c.generation})
		if refusal(err) {
			return edge, false, nil
		}
		return edge, err == nil, err
	}
	if !a.authority.Attempt.Set {
		return edge, false, nil
	}
	reader := a.authority.Attempt.Value
	if c.run == reader.RunID && c.node == reader.NodeID && c.attempt == reader.Attempt && c.generation == reader.Generation {
		edge.Kind = blob.EdgeMemoHit
		return edge, true, nil
	}
	if c.run == "" || c.node == "" {
		return edge, false, nil
	}
	selected, err := blobCandidateSelected(a.capability.Team, c, reads.node)
	if err != nil || !selected {
		return edge, false, err
	}
	if c.run == reader.RunID {
		deps, err := reads.dependencies()
		edge.Kind = blob.EdgeDependency
		return edge, deps.nodes[c.node], err
	}
	deps, err := reads.dependencies()
	if err != nil {
		return edge, false, err
	}
	if !slices.Contains(scope.ReadRefs, c.ref) {
		return edge, false, nil
	}
	for _, ref := range deps.refs {
		if ref.Pipeline != c.pipeline || ref.Job != c.node {
			continue
		}
		pinned, err := reads.pinnedRun(c.pipeline)
		edge.Kind = blob.EdgeDeclaredReference
		return edge, pinned == c.run, err
	}
	return edge, false, nil
}

func blobDependenciesTx(ctx context.Context, tx *storeTx, team Team, run, node string) (map[string]bool, []nodewire.PipelineReference, error) {
	rows, err := tx.queryContext(ctx, "SELECT node_id,spec_json FROM nodes WHERE team=? AND run_id=?", team, run)
	if err != nil {
		return nil, nil, err
	}
	specs := map[string]nodewire.JobSpec{}
	groups := map[string][]string{}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, nil, errors.Join(err, rows.Close())
		}
		var spec nodewire.JobSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return nil, nil, errors.Join(err, rows.Close())
		}
		specs[id] = spec
		for _, group := range spec.Groups {
			groups[group] = append(groups[group], id)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, nil, err
	}
	visited := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if visited[id] {
			return
		}
		visited[id] = true
		s := specs[id]
		for _, dep := range append(slices.Clone(s.Needs), s.NeedsIfPresent...) {
			if _, ok := specs[dep]; ok {
				visit(dep)
			}
		}
		for _, input := range s.Consumes {
			if _, ok := specs[input.Producer]; ok {
				visit(input.Producer)
			}
		}
		for _, group := range s.NeedsGenerated {
			for _, member := range groups[group] {
				visit(member)
			}
		}
		if s.OnFailureOf != "" {
			visit(s.OnFailureOf)
		}
	}
	visit(node)
	delete(visited, node)
	return visited, specs[node].References, nil
}

// ReadableBlobs answers existence only within the transaction's authorized read set.
func (t *Tenant) ReadableBlobs(ctx context.Context, request blob.HasManyRequest) (blob.Presence, error) {
	return inTxResult(ctx, t.s, func(tx *storeTx) (blob.Presence, error) {
		return readableBlobsTx(ctx, tx, t.team, request)
	})
}

func readableBlobsTx(ctx context.Context, tx *storeTx, team Team, request blob.HasManyRequest) (blob.Presence, error) {
	result := blob.Presence{}
	p, err := resolveTeamAuthorityTx(ctx, tx, team, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: request.Authority.CapabilityRef}, sameTeam)
	if err != nil {
		return result, err
	}
	grant := capability.DataRead
	if p.Capability.Delivery == capability.DeliveryBootstrap {
		grant = capability.SourceRead
	}
	a, err := resolveBlobAuthorityTx(ctx, tx, team, request.Authority, grant)
	if err != nil {
		return result, err
	}
	seen := map[blob.Digest]bool{}
	for _, digest := range request.Digests {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if err := tx.checkBlobBudget(ctx, request.Budget); err != nil {
			return blob.Presence{}, err
		}
		if seen[digest] {
			continue
		}
		seen[digest] = true
		if _, err := requireBlobTx(ctx, tx, team, digest); errors.Is(err, blob.ErrNotFound) {
			continue
		} else if err != nil {
			return result, err
		}
		own, err := readOwnBlobReceiptTx(ctx, tx, a.source, digest)
		if err != nil {
			return result, err
		}
		if own.Set {
			result.Present = append(result.Present, digest)
			continue
		}
		set, err := firstBlobReadEdgeTx(ctx, tx, a, digest)
		if err != nil {
			return result, err
		}
		if len(set.Edges) > 0 {
			result.Present = append(result.Present, digest)
		}
	}
	if err := tx.checkBlobBudget(ctx, request.Budget); err != nil {
		return blob.Presence{}, err
	}
	return result, nil
}

func blobCandidateNodeReader(ctx context.Context, tx *storeTx, team Team, candidates []blobReadCandidate) func(runspec.NodeRef) (runstate.NodeRow, error) {
	type result struct {
		node runstate.NodeRow
		err  error
	}
	load := sync.OnceValues(func() (map[runspec.NodeRef]result, error) {
		refs := make([]runspec.NodeRef, 0)
		seen := map[runspec.NodeRef]bool{}
		for _, c := range candidates {
			ref := runspec.NodeRef{RunID: runspec.RunID(c.run), NodeID: runspec.NodeID(c.node)}
			if ref.RunID == "" || ref.NodeID == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			refs = append(refs, ref)
		}
		keys, err := json.Marshal(refs)
		if err != nil {
			return nil, err
		}
		query := blobCandidateNodesSQL
		if tx.dialect == DialectPostgres {
			query = postgresBlobCandidateNodesSQL
		}
		rows, err := tx.queryContext(ctx, query, team, string(keys))
		if err != nil {
			return nil, err
		}
		nodes := map[runspec.NodeRef]result{}
		for rows.Next() {
			scanner := blobBatchNodeScanner{rowScanner: rows}
			node, err := scanNodeColumns(tx.store, team, &scanner, "", true)
			if scanner.err != nil {
				return nil, errors.Join(scanner.err, rows.Close())
			}
			nodes[node.Ref] = result{node, err}
		}
		return nodes, errors.Join(rows.Err(), rows.Close())
	})
	return func(ref runspec.NodeRef) (runstate.NodeRow, error) {
		nodes, err := load()
		if err != nil {
			return runstate.NodeRow{}, err
		}
		node, ok := nodes[ref]
		if !ok {
			return readNodeTx(ctx, tx, team, ref)
		}
		return node.node, node.err
	}
}

type blobBatchNodeScanner struct {
	rowScanner
	err error
}

func (r *blobBatchNodeScanner) Scan(dest ...any) error {
	r.err = r.rowScanner.Scan(dest...)
	return r.err
}

func blobCandidateSelected(team string, c blobReadCandidate, readNode func(runspec.NodeRef) (runstate.NodeRow, error)) (bool, error) {
	row, err := readNode(runspec.NodeRef{RunID: runspec.RunID(c.run), NodeID: runspec.NodeID(c.node)})
	if err != nil {
		return false, err
	}
	if row.Status != runstate.StatusDone {
		return false, nil
	}
	for _, key := range []*blob.RecordKey{row.OutputRecord, row.ManifestRecord} {
		if key == nil || key.Team != team || key.Kind != c.kind || key.Name != c.name {
			continue
		}
		namespace, err := blob.RecordNamespace(*key)
		if err != nil {
			return false, err
		}
		if namespace == c.scope {
			return true, nil
		}
	}
	return false, nil
}

// Budgets measure elapsed work, independently of the authorization snapshot.
func (tx *storeTx) checkBlobBudget(ctx context.Context, budget blob.Budget) error {
	if budget.Deadline.IsZero() {
		return nil
	}
	now, err := tx.readClock(ctx)
	if err != nil {
		return err
	}
	if !now.Before(budget.Deadline) {
		return blob.ErrBudget
	}
	return nil
}
