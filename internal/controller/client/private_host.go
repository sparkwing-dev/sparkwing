package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// LocalHostClient binds private host state and authority reads to one awarded run.
type LocalHostClient struct {
	transport *engineClient
	run       string
	node      string
	mu        sync.Mutex
	nodes     map[string]localNodeBearer
	closed    bool
	// perf: the run's sealed spec as last received, which snapshots then share read-only.
	spec            *runspec.Spec
	accepted        *heldAccepted
	verifiedRequest *runspec.Request
	verifiedSecrets []string
	rowMu           sync.Mutex
	rows            runstate.RunSnapshot
}

type heldAccepted struct {
	compactRoot runspec.Hash
	identity    localhostwire.AcceptedIdentity
	request     runspec.SealedRequest
	spec        *runspec.Spec
	plan        json.RawMessage
}

type localNodeBearer struct {
	raw        string
	prefix     string
	unit       string
	generation int64
}

// ReadLocalPublication exports terminal local state under operating-system peer authority.
func ReadLocalPublication(ctx context.Context, options EngineOptions, run string) (runstate.LocalPublication, error) {
	c, err := newEngineClient(options)
	if err != nil {
		return runstate.LocalPublication{}, err
	}
	var result runstate.LocalPublication
	err = c.request(ctx, "GET", "/api/v1/runs/{run}/local-host/snapshot", "/api/v1/runs/"+url.PathEscape(run)+"/local-host/snapshot", "", nil, &result)
	if err == nil && result.Run.ID != run {
		err = localHostClientRefusal()
	}
	return result, err
}

// NewLocalHostClient uses the authenticated local controller API without opening state.
func NewLocalHostClient(options EngineOptions, runID string) (*LocalHostClient, error) {
	if runID == "" || options.Bearer == nil {
		return nil, errors.New("local host requires a run and awarded bearer")
	}
	c := &LocalHostClient{run: runID, nodes: make(map[string]localNodeBearer)}
	bearer := options.Bearer
	options.Bearer = func(ctx context.Context) (string, error) {
		if err := c.live(); err != nil {
			return "", err
		}
		raw, err := bearer(ctx)
		if err != nil {
			return "", err
		}
		if err := c.live(); err != nil {
			return "", err
		}
		return raw, nil
	}
	transport, err := newEngineClient(options)
	if err != nil {
		return nil, err
	}
	c.transport = transport
	return c, nil
}

// NewNodeHostClient confines private state and authority reads to one awarded node.
func NewNodeHostClient(options EngineOptions, runID, nodeID string) (*LocalHostClient, error) {
	if nodeID == "" {
		return nil, errors.New("node host requires its awarded node")
	}
	c, err := NewLocalHostClient(options, runID)
	if err == nil {
		c.node = nodeID
	}
	return c, err
}

func (c *LocalHostClient) request(ctx context.Context, method, suffix, node string, body, result any) error {
	if err := c.live(); err != nil {
		return err
	}
	pattern, path := "/api/v1/runs/{run}/local-host", "/api/v1/runs/"+url.PathEscape(c.run)+"/local-host"
	if c.node != "" {
		if node != "" && node != c.node {
			return localHostClientRefusal()
		}
		node = c.node
	}
	if node != "" {
		pattern, path = pattern+"/nodes/{job}", path+"/nodes/"+url.PathEscape(node)
	}
	return c.transport.request(ctx, method, pattern+suffix, path+suffix, "", body, result)
}

func (c *LocalHostClient) live() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("local host client is closed")
	}
	return nil
}

func (c *LocalHostClient) readState(ctx context.Context, suffix, node string, result any) error {
	return RetryHeldRequest(ctx, c.transport, func(ctx context.Context) error {
		return c.request(ctx, "GET", suffix, node, nil, result)
	})
}

// ReadSnapshot reads the private execution snapshot under the current owner fence.
func (c *LocalHostClient) ReadSnapshot(ctx context.Context, run string) (runstate.RunSnapshot, error) {
	return c.readSnapshot(ctx, run, "")
}

// ReadOwnerRows refreshes the owner baseline and returns an independent snapshot.
func (c *LocalHostClient) ReadOwnerRows(ctx context.Context, run string) (runstate.RunSnapshot, error) {
	c.rowMu.Lock()
	defer c.rowMu.Unlock()
	if err := c.RefreshOwnerRows(ctx, run, &c.rows); err != nil {
		return runstate.RunSnapshot{}, err
	}
	result := *deepCopy(&c.rows)
	result.OwnerRows = runstate.OwnerRows{Version: c.rows.OwnerRows.Version}
	return result, nil
}

// RefreshOwnerRows reads current state into a projection owned by the caller.
// The caller must retire its previous view before refreshing in place.
func (c *LocalHostClient) RefreshOwnerRows(ctx context.Context, run string, snapshot *runstate.RunSnapshot) error {
	ctx, cancel := c.transport.callContext(ctx, 0)
	defer cancel()
	if base := snapshot.OwnerRows.Version; base != "" {
		update, _, modified, err := c.waitSnapshot(ctx, run, base, base, 0)
		if err == nil {
			if !modified {
				return nil
			}
			if update.OwnerRows.Base == "" {
				*snapshot = update
				return nil
			}
			if err = snapshot.ApplyOwnerRows(update); err == nil {
				return nil
			}
		} else if !errors.Is(err, errInvalidOwnerRows) {
			return err
		}
		slog.WarnContext(ctx, "invalid owner snapshot delta, reading full snapshot", "run", run)
		snapshot.OwnerRows = runstate.OwnerRows{}
	}
	full, err := c.readSnapshot(ctx, run, "1")
	if err != nil {
		return err
	}
	*snapshot = full
	return nil
}

// SeedAccepted records accepted documents from this client's direct node award so
// node snapshot reads can omit them when the controller's live award holds the same identity.
func (c *LocalHostClient) SeedAccepted(executionRunID string, request runspec.SealedRequest, spec runspec.Spec, plan json.RawMessage, planHash runspec.Hash, generation int64) {
	if c.node == "" || executionRunID == "" || executionRunID != c.run {
		return
	}
	held, ok := buildHeldAccepted(executionRunID, request, spec, plan, planHash, generation)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.accepted != nil {
		return
	}
	c.accepted = held
}

// safety: validates award-level structural identity, masking seal and exclusion of
// protected/rotation-envelopable arguments without repeating full canonical hashing
// already enforced by the trusted acceptance writer.
func buildHeldAccepted(executionRunID string, request runspec.SealedRequest, spec runspec.Spec, plan json.RawMessage, planHash runspec.Hash, generation int64) (*heldAccepted, bool) {
	if executionRunID == "" || generation <= 0 ||
		request.Version != 1 || request.Hash == "" || request.RunID == "" || request.Request.Team == "" ||
		len(request.Request.SecretArgs.Value) > 0 || (!request.Request.SecretArgs.Set && len(request.Request.RequestedArgs) > 0) ||
		spec.Version != 1 || runspec.CheckMaskingSeal(spec) != nil ||
		spec.Hash == "" || planHash == "" ||
		spec.PlanHash != planHash || spec.Request.Hash != request.Hash ||
		spec.Request.RunID != request.RunID || spec.Request.Request.Team != request.Request.Team ||
		len(spec.Resolved.SecretArgs) > 0 ||
		len(spec.Resolved.SecretRegistration.Values) > 0 ||
		len(spec.Resolved.SecretRegistration.Defaults) > 0 ||
		len(spec.Resolved.SecretRegistration.ListArgs) > 0 ||
		len(plan) == 0 || string(plan) == "null" {
		return nil, false
	}
	for _, decl := range spec.Resolved.ArgumentDeclarations {
		if decl.Secret {
			return nil, false
		}
	}
	identity := localhostwire.AcceptedIdentity{
		RunID:       executionRunID,
		RequestHash: string(request.Hash),
		SpecHash:    string(spec.Hash),
		PlanHash:    string(planHash),
		Generation:  generation,
	}
	if !identity.Valid() {
		return nil, false
	}
	reqCopy := deepCopy(&request)
	specCopy := deepCopy(&spec)
	planCopy := append(json.RawMessage(nil), plan...)
	return &heldAccepted{
		identity: identity,
		request:  *reqCopy,
		spec:     specCopy,
		plan:     planCopy,
	}, true
}

// SeedCompactAccepted binds a verified job projection to its private snapshot before startup.
func (c *LocalHostClient) SeedCompactAccepted(request runspec.SealedRequest, accepted controllerwire.PlanAccepted) error {
	var plan nodewire.PlanDoc
	if accepted.JobSeal == nil || json.Unmarshal(accepted.Plan, &plan) != nil {
		return errors.New("compact award lacks a sealed job projection")
	}
	if err := runspec.VerifyHostedJobSeal(c.run, c.node, accepted.JobSeal.Root, accepted.Spec, plan, *accepted.JobSeal); err != nil {
		return err
	}
	held, ok := buildHeldAccepted(c.run, request, accepted.Spec, accepted.Plan, accepted.PlanHash, accepted.AcceptedGeneration)
	if !ok {
		return errors.New("compact award lacks a valid startup identity")
	}
	held.compactRoot = accepted.JobSeal.Root
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.accepted != nil {
		return errors.New("compact award cannot replace held acceptance")
	}
	c.accepted = held
	return nil
}

func (c *LocalHostClient) hasCompactAccepted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accepted != nil && c.accepted.compactRoot != ""
}

func (c *LocalHostClient) heldAccepted() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accepted == nil {
		return ""
	}
	return c.accepted.identity.Format()
}

func (c *LocalHostClient) verifiedProcessInputs() (runspec.Request, []string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.node == "" || c.verifiedRequest == nil {
		return runspec.Request{}, nil, false
	}
	return *deepCopy(c.verifiedRequest), slices.Clone(c.verifiedSecrets), true
}

func (c *LocalHostClient) readNodeSnapshot(ctx context.Context) (localhostwire.LocalNodeSnapshot, error) {
	var result localhostwire.LocalNodeSnapshot
	held := &heldRead{}
	path := "/api/v1/runs/" + url.PathEscape(c.run) + "/local-host/nodes/" + url.PathEscape(c.node) + "/snapshot"
	err := RetryHeldRequest(ctx, c.transport, func(ctx context.Context) error {
		if err := c.live(); err != nil {
			return err
		}
		result, *held = localhostwire.LocalNodeSnapshot{}, heldRead{accepted: c.heldAccepted(), compact: c.hasCompactAccepted()}
		return c.transport.send(ctx, "GET", "/api/v1/runs/{run}/local-host/nodes/{job}/snapshot", path, "", nil, &result, held)
	})
	if err != nil {
		return localhostwire.LocalNodeSnapshot{}, err
	}
	if err := c.acceptNodeSnapshot(&result.RunSnapshot, held); err != nil {
		return localhostwire.LocalNodeSnapshot{}, err
	}
	return result, nil
}

// safety: verifies node snapshot omissions and full replies against private held copies, failing
// closed on any mismatch or malformed omission header without exposing seal values.
func (c *LocalHostClient) acceptNodeSnapshot(snapshot *runstate.RunSnapshot, held *heldRead) error {
	if snapshot.Run.ID != c.run {
		return errors.New("local host snapshot names another run")
	}
	if held.acceptedOmittedMalformed {
		return errors.New("controller left out accepted documents with an invalid identity")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accepted != nil && c.accepted.compactRoot != "" {
		if held.compactRoot == "" {
			return &apierr.Error{Code: hosterr.Unavailable, Message: "controller omitted the stored root for a compact award; retry after hosted controllers finish upgrading"}
		}
		if held.compactRoot != c.accepted.compactRoot {
			return errors.New("controller did not verify the compact award against the stored root")
		}
		// safety: when omission is unavailable, the matching live root still vouches for the verified held job.
		if held.acceptedOmitted == "" {
			if snapshot.Run.Spec == nil || len(snapshot.Run.Plan) == 0 || string(snapshot.Run.Plan) == "null" ||
				held.acceptedGeneration != c.accepted.identity.Generation ||
				string(snapshot.Run.Spec.Hash) != c.accepted.identity.SpecHash ||
				snapshot.Run.PlanHash != c.accepted.identity.PlanHash || !reflect.DeepEqual(snapshot.Run.Request, c.accepted.request) {
				return errors.New("controller returned a full snapshot inconsistent with the stored root")
			}
			c.restoreAcceptedNodeDocuments(snapshot)
			return nil
		}
	}
	if held.acceptedOmitted != "" {
		planAbsent := len(snapshot.Run.Plan) == 0 || string(snapshot.Run.Plan) == "null"
		if held.accepted == "" || held.acceptedOmitted != held.accepted ||
			c.accepted == nil || c.accepted.identity.Format() != held.acceptedOmitted ||
			snapshot.Run.Spec != nil || !planAbsent ||
			snapshot.Run.PlanHash != c.accepted.identity.PlanHash ||
			string(snapshot.Run.Request.Hash) != c.accepted.identity.RequestHash ||
			!reflect.DeepEqual(snapshot.Run.Request, c.accepted.request) ||
			(held.acceptedGeneration != 0 && held.acceptedGeneration != c.accepted.identity.Generation) {
			return errors.New("controller left out accepted documents this host does not hold")
		}
		c.restoreAcceptedNodeDocuments(snapshot)
		return nil
	}
	if c.accepted != nil {
		if snapshot.Run.Spec == nil || len(snapshot.Run.Plan) == 0 || string(snapshot.Run.Plan) == "null" ||
			string(snapshot.Run.Request.Hash) != c.accepted.identity.RequestHash ||
			!reflect.DeepEqual(snapshot.Run.Request, c.accepted.request) ||
			string(snapshot.Run.Spec.Hash) != c.accepted.identity.SpecHash ||
			!reflect.DeepEqual(snapshot.Run.Spec, c.accepted.spec) ||
			snapshot.Run.PlanHash != c.accepted.identity.PlanHash ||
			(held.acceptedGeneration != 0 && held.acceptedGeneration != c.accepted.identity.Generation) {
			return errors.New("controller returned accepted documents that differ from what this host holds")
		}
		if !bytes.Equal(snapshot.Run.Plan, c.accepted.plan) {
			planHash, err := runspec.CanonicalHash(snapshot.Run.Plan)
			if err != nil || string(planHash) != c.accepted.identity.PlanHash {
				return errors.New("controller returned accepted documents that differ from what this host holds")
			}
		}
		c.verifiedRequest = deepCopy(&c.accepted.request.Request)
		c.verifiedSecrets = slices.Clone(c.accepted.spec.Resolved.SecretNames)
		return nil
	}
	if snapshot.Run.Spec != nil {
		c.verifiedRequest = deepCopy(&snapshot.Run.Request.Request)
		c.verifiedSecrets = slices.Clone(snapshot.Run.Spec.Resolved.SecretNames)
		if held.acceptedGeneration > 0 {
			if built, ok := buildHeldAccepted(c.run, snapshot.Run.Request, *snapshot.Run.Spec, snapshot.Run.Plan, runspec.Hash(snapshot.Run.PlanHash), held.acceptedGeneration); ok {
				c.accepted = built
			}
		}
	}
	return nil
}

func (c *LocalHostClient) restoreAcceptedNodeDocuments(snapshot *runstate.RunSnapshot) {
	snapshot.Run.Spec = deepCopy(c.accepted.spec)
	snapshot.Run.Plan = append(json.RawMessage(nil), c.accepted.plan...)
	c.verifiedRequest = deepCopy(&c.accepted.request.Request)
	c.verifiedSecrets = slices.Clone(c.accepted.spec.Resolved.SecretNames)
}

func (c *LocalHostClient) readSnapshot(ctx context.Context, run, rowsHeld string) (runstate.RunSnapshot, error) {
	var result runstate.RunSnapshot
	if run != c.run {
		return result, localHostClientRefusal()
	}
	if c.node != "" {
		nodeSnapshot, err := c.readNodeSnapshot(ctx)
		if err != nil {
			return runstate.RunSnapshot{}, err
		}
		result = nodeSnapshot.RunSnapshot
	} else {
		held := &heldRead{}
		err := RetryHeldRequest(ctx, c.transport, func(ctx context.Context) error {
			if err := c.live(); err != nil {
				return err
			}
			result, *held = runstate.RunSnapshot{}, heldRead{spec: c.heldSpec(), rowsHeld: rowsHeld}
			return c.transport.send(ctx, "GET", "/api/v1/runs/{run}/local-host/snapshot", "/api/v1/runs/"+url.PathEscape(c.run)+"/local-host/snapshot", "", nil, &result, held)
		})
		if err == nil {
			err = c.acceptOwnerRows(&result, nil, held)
		}
		if err != nil {
			return runstate.RunSnapshot{}, err
		}
	}
	if result.Run.ID != c.run {
		return runstate.RunSnapshot{}, errors.New("local host snapshot names another run")
	}
	return result, nil
}

func (c *LocalHostClient) heldSpec() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.spec == nil {
		return ""
	}
	return string(c.spec.Hash)
}

// safety: one step accepts a run snapshot. It refuses another run's before touching the held
// spec, lets an answer leave out only the exact spec this host named, and keeps the held spec
// private: it stores a copy and hands out copies, so no caller can change it under its hash.
func (c *LocalHostClient) acceptSnapshot(snapshot *runstate.RunSnapshot, held *heldRead) error {
	if snapshot.Run.ID != c.run {
		return errors.New("local host snapshot names another run")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if held.specOmitted == "" {
		if snapshot.Run.Spec != nil && snapshot.Run.Spec.Hash != "" {
			c.spec = deepCopy(snapshot.Run.Spec)
		}
		return nil
	}
	if snapshot.Run.Spec != nil || held.specOmitted != held.spec || c.spec == nil || string(c.spec.Hash) != held.specOmitted {
		return errors.New("controller left out a sealed spec this host does not hold")
	}
	if held.rowsBase == "" {
		snapshot.Run.Spec = deepCopy(c.spec)
	}
	return nil
}

var errInvalidOwnerRows = errors.New("controller sent an invalid owner snapshot delta")

func (c *LocalHostClient) acceptOwnerRows(snapshot *runstate.RunSnapshot, allowed *[]runspec.NodeID, held *heldRead) error {
	negotiated := held.rowsHeld != "" && strings.HasPrefix(held.version, "rows1.")
	if held.rowsBase != "" && (!negotiated || held.rowsBase != held.rowsHeld || held.rowsBase != held.after || held.rowsBase == held.version || allowed == nil || len(snapshot.Nodes) == 0) {
		return errInvalidOwnerRows
	}
	if err := c.acceptSnapshot(snapshot, held); err != nil {
		if held.rowsBase != "" {
			return errors.Join(errInvalidOwnerRows, err)
		}
		return err
	}
	if negotiated {
		snapshot.OwnerRows = runstate.OwnerRows{Version: held.version, Base: held.rowsBase}
		if allowed != nil {
			snapshot.OwnerRows.SpecOmitted = runspec.Hash(held.specOmitted)
			snapshot.OwnerRows.Allowed = *allowed
		}
	}
	return nil
}

// WaitSnapshot reads the private execution snapshot once its version differs from
// after, letting the controller hold the read for up to wait. Modified is false
// when the bound passed with the version unchanged; the snapshot is then empty.
// Version is the answer's own, empty from a controller that sends none.
func (c *LocalHostClient) WaitSnapshot(ctx context.Context, run, after string, wait time.Duration) (snapshot runstate.RunSnapshot, version string, modified bool, err error) {
	if wait <= 0 {
		return runstate.RunSnapshot{}, "", false, localHostClientRefusal()
	}
	return c.waitSnapshot(ctx, run, after, "", wait)
}

// WaitOwnerRows requests a delta for an applied owner projection. The caller
// applies the returned rows before using its version as a new baseline.
func (c *LocalHostClient) WaitOwnerRows(ctx context.Context, run, after string, wait time.Duration) (runstate.RunSnapshot, string, bool, error) {
	if wait <= 0 {
		return runstate.RunSnapshot{}, "", false, localHostClientRefusal()
	}
	// safety: a wait cannot install a baseline. An owner whose ordinary read used the
	// legacy projection must wait on that same projection.
	if !strings.HasPrefix(after, "rows1.") {
		return c.WaitSnapshot(ctx, run, after, wait)
	}
	ctx, cancel := c.transport.callContext(ctx, wait)
	defer cancel()
	snapshot, version, modified, err := c.waitSnapshot(ctx, run, after, after, wait)
	if errors.Is(err, errInvalidOwnerRows) {
		slog.WarnContext(ctx, "invalid held owner snapshot delta, reading full snapshot", "run", run)
		full, err := c.readSnapshot(ctx, run, "1")
		return full, full.OwnerRows.Version, err == nil, err
	}
	return snapshot, version, modified, err
}

func (c *LocalHostClient) waitSnapshot(ctx context.Context, run, after, rowsHeld string, wait time.Duration) (snapshot runstate.RunSnapshot, version string, modified bool, err error) {
	if run != c.run || c.node != "" || after == "" {
		return runstate.RunSnapshot{}, "", false, localHostClientRefusal()
	}
	ctx, cancel := c.transport.callContext(ctx, wait)
	defer cancel()
	read := func(ctx context.Context) error {
		if err := c.live(); err != nil {
			return err
		}
		snapshot = runstate.RunSnapshot{}
		held := &heldRead{after: after, wait: wait, spec: c.heldSpec(), rowsHeld: rowsHeld}
		path := "/api/v1/runs/" + url.PathEscape(c.run) + "/local-host/snapshot"
		var response localhostwire.OwnerSnapshotDelta
		err := c.transport.send(ctx, "GET", "/api/v1/runs/{run}/local-host/snapshot", path, "", nil, &response, held)
		snapshot = response.RunSnapshot
		version, modified = held.version, !held.unmodified
		if err != nil && held.rowsBase != "" {
			return errors.Join(errInvalidOwnerRows, err)
		}
		if err == nil && modified {
			err = c.acceptOwnerRows(&snapshot, response.Allowed, held)
		}
		if err == nil && !modified && (held.rowsBase != "" || version != "" && version != after) {
			if rowsHeld != "" {
				return errInvalidOwnerRows
			}
			return errors.New("controller sent an inconsistent owner snapshot 304")
		}
		return err
	}
	// safety: a team past its request budget slows its owners rather than failing their runs.
	for attempt := 0; ; attempt++ {
		err = retryHeldRequest(ctx, read)
		var limited *apierr.Error
		if !errors.As(err, &limited) || limited.Code != hosterr.RateLimited {
			break
		}
		delay := RetryBackoff(attempt, time.Second)
		if advised, ok := hosterr.RetryDelay(err); ok {
			delay = max(delay, advised+RetryJitter(attempt))
		}
		if waitFor(ctx, delay) != nil {
			return runstate.RunSnapshot{}, "", false, context.Cause(ctx)
		}
	}
	if err != nil {
		return runstate.RunSnapshot{}, "", false, err
	}
	return snapshot, version, modified, nil
}

// ReadNode reads private execution state for one node of the awarded run.
func (c *LocalHostClient) ReadNode(ctx context.Context, ref runspec.NodeRef) (runstate.NodeRow, error) {
	var result runstate.NodeRow
	if ref.RunID != runspec.RunID(c.run) || ref.NodeID == "" {
		return result, localHostClientRefusal()
	}
	if c.node != "" && ref.NodeID != runspec.NodeID(c.node) {
		snapshot, err := c.readNodeSnapshot(ctx)
		if err != nil {
			return result, err
		}
		if snapshot.Run.ID != c.run {
			return result, localHostClientRefusal()
		}
		if source := snapshot.RecoverySource; source != nil && source.Ref == ref {
			if key, ok := snapshot.ArtifactSources[string(ref.NodeID)]; ok {
				source.ManifestRecord = &key
			}
			return *source, nil
		}
		if key, ok := snapshot.ArtifactSources[string(ref.NodeID)]; ok {
			return runstate.NodeRow{Ref: ref, Status: runstate.StatusDone, ManifestRecord: &key}, nil
		}
		return result, localHostClientRefusal()
	}
	if err := c.readState(ctx, "", string(ref.NodeID), &result); err != nil {
		return runstate.NodeRow{}, err
	}
	if result.Ref != ref {
		return runstate.NodeRow{}, errors.New("local host node names another execution")
	}
	return result, nil
}

// ReadReplayMembership reads the accepted members a job-bound host's generator replay must reconstruct; bound is
// false for a run-wide host, which reads those jobs directly. A controller that predates the route refuses with a
// version error instead of the host falling back to a broader read.
func (c *LocalHostClient) ReadReplayMembership(ctx context.Context) (membership runstate.ReplayMembership, bound bool, err error) {
	if c.node == "" {
		return membership, false, nil
	}
	err = c.readState(ctx, "/replay-membership", "", &membership)
	var missing *apierr.Error
	if errors.As(err, &missing) && missing.Code == apierr.NotFound && missing.Message == "route not found" {
		err = &apierr.Error{Code: hosterr.VersionUnsupported, Message: "the controller cannot check a generated job's sibling members for replay; upgrade the controller to v0.85.1 or later"}
	}
	return membership, true, err
}

// ReadFailure reads the persisted recovery source under the host's current award.
func (c *LocalHostClient) ReadFailure(ctx context.Context, source runspec.NodeRef, generation int64) (*nodewire.JobFailure, error) {
	if source.RunID != runspec.RunID(c.run) {
		return nil, localHostClientRefusal()
	}
	if err := c.live(); err != nil {
		return nil, err
	}
	return c.transport.ReadFailure(ctx, c.run, string(source.NodeID), generation)
}

// TransitionRun submits an edge while the server derives its actor and fence.
func (c *LocalHostClient) TransitionRun(ctx context.Context, change runstate.RunTransition) (runstate.Applied, error) {
	var result runstate.Applied
	if c.node != "" || change.RunID != runspec.RunID(c.run) {
		return result, localHostClientRefusal()
	}
	body := localhostwire.LocalRunTransition{To: change.To, Cause: change.Cause, Reason: change.Reason, MaskedError: change.MaskedError}
	err := c.request(ctx, "POST", "/transition", "", body, &result)
	return result, err
}

// FinishRunAndUnit commits the terminal policy verdict and owner completion atomically.
func (c *LocalHostClient) FinishRunAndUnit(ctx context.Context, finish runstate.FinishRunRequest) (runstate.Applied, error) {
	var result runstate.Applied
	change := finish.Transition
	if c.node != "" || change.RunID != runspec.RunID(c.run) || finish.Unit != change.Actor.Owner {
		return result, localHostClientRefusal()
	}
	body := localhostwire.LocalRunCompletion{Cause: change.Cause, Reason: change.Reason, MaskedError: change.MaskedError}
	err := RetryHeldRequest(ctx, c.transport, func(ctx context.Context) error {
		return c.request(ctx, "POST", "/finish", "", body, &result)
	})
	return result, err
}

// TransitionNode selects retained holder credentials without sending actor authority.
func (c *LocalHostClient) TransitionNode(ctx context.Context, ref runspec.NodeRef, actor runstate.Actor, body runstate.NodeCommandPayload) (runstate.Applied, error) {
	var result runstate.Applied
	if ref.RunID != runspec.RunID(c.run) || ref.NodeID == "" {
		return result, localHostClientRefusal()
	}
	selected := c
	if actor.Kind == runstate.ActorHolder && c.node == "" {
		transport, award, err := c.nodeTransport(ctx, ref)
		if err != nil {
			return result, err
		}
		if actor.CapabilityPrefix != award.prefix || actor.Generation != runspec.ClaimGeneration(award.generation) {
			return result, localHostClientRefusal()
		}
		selected = &LocalHostClient{transport: transport, run: c.run}
	}
	err := selected.transport.retryUndeliveredJobRequest(ctx, func(ctx context.Context) error {
		return selected.request(ctx, "POST", "/transition", string(ref.NodeID), body, &result)
	})
	return result, err
}

// ReadAuthentication refreshes only authority within the host's awarded run.
func (c *LocalHostClient) ReadAuthentication(ctx context.Context, lookup capability.CredentialLookup, evidence capability.RequestEvidence) (capability.AuthenticationSnapshot, error) {
	var response localhostwire.LocalAuthentication
	err := RetryHeldRequest(ctx, c.transport, func(ctx context.Context) error {
		return c.request(ctx, "POST", "/authentication", "", localhostwire.LocalAuthenticationRequest{Lookup: lookup, Evidence: evidence}, &response)
	})
	if err != nil {
		return capability.AuthenticationSnapshot{}, err
	}
	if len(response.Digests) != len(response.Snapshot.Authorities) || len(response.Digests) == 0 || response.Digests[0] != lookup.Digest {
		return capability.AuthenticationSnapshot{}, errors.New("local authority snapshot has inconsistent digests")
	}
	for i, digest := range response.Digests {
		response.Snapshot.Authorities[i].Principal.Capability.Digest = digest
	}
	return response.Snapshot, nil
}

// CheckBinding asks the controller to resolve authority before checking persisted relations.
func (c *LocalHostClient) CheckBinding(ctx context.Context, principal capability.Principal, rule capability.BindingRule, target capability.Target) error {
	var result localhostwire.LocalBindingChecked
	err := RetryHeldRequest(ctx, c.transport, func(ctx context.Context) error {
		return c.request(ctx, "POST", "/binding", "", localhostwire.LocalBindingRequest{Authority: principal.Authority, Rule: rule, Target: target}, &result)
	})
	if err != nil {
		return err
	}
	if !result.Checked {
		return errors.New("local binding check was not acknowledged")
	}
	return nil
}

// Principal authenticates the awarded owner with a fresh authority and liveness snapshot.
func (c *LocalHostClient) Principal(ctx context.Context) (capability.Principal, error) {
	if err := c.live(); err != nil {
		return capability.Principal{}, err
	}
	raw, err := c.transport.bearer(ctx)
	if err != nil {
		return capability.Principal{}, err
	}
	pattern := "/api/v1/claims/{claim}/heartbeat"
	route, ok := capability.LookupRoute("POST", pattern)
	if !ok {
		return capability.Principal{}, errors.New("owner heartbeat policy is unavailable")
	}
	authenticated, err := capability.NewAuthenticator(c).Authenticate(ctx, capability.Presentation{Class: capability.CredentialBearer, Raw: raw, Evidence: capability.RequestEvidence{Target: capability.Target{RunID: c.run, NodeID: c.node}}}, route)
	if err == nil && c.node != "" {
		p := authenticated.Principal.Capability
		c.mu.Lock()
		c.nodes[c.node] = localNodeBearer{prefix: p.Prefix, generation: p.Binding.Generation, unit: p.UnitID}
		c.mu.Unlock()
	}
	return authenticated.Principal, err
}

// AdoptClaim retains a separately awarded node bearer after fresh ownership checks.
func (c *LocalHostClient) AdoptClaim(ctx context.Context, claim runstate.ReconciledNode) error {
	if c.node != "" || claim.Kind != runstate.Execute || claim.Claim == nil || len(claim.Bearer) == 0 || claim.Node.Ref.RunID != runspec.RunID(c.run) || claim.Node.Ref.NodeID == "" {
		return localHostClientRefusal()
	}
	owner, err := c.Principal(ctx)
	if err != nil {
		return err
	}
	row, err := c.ReadNode(ctx, claim.Node.Ref)
	if err != nil {
		return err
	}
	if row.CapabilityPrefix != claim.Claim.CapabilityPrefix || row.Generation != claim.Claim.Generation || row.ClaimedBy != claim.Claim.Holder || row.OwnerCapabilityPrefix != owner.Capability.Prefix || row.ClaimedBy != owner.Capability.Binding.Holder || row.Ref != claim.Node.Ref || row.Generation != claim.Node.Generation || row.CapabilityPrefix != claim.Node.CapabilityPrefix {
		return localHostClientRefusal()
	}
	raw := string(claim.Bearer)
	lookup := capability.CredentialLookup{Class: capability.CredentialBearer, Audience: capability.Controller, Digest: sha256.Sum256(claim.Bearer)}
	snapshot, err := c.ReadAuthentication(ctx, lookup, capability.RequestEvidence{Target: capability.Target{Team: owner.Capability.Team, RunID: c.run, NodeID: string(row.Ref.NodeID)}})
	if err != nil {
		return err
	}
	principal, err := capability.ValidateAuthority(snapshot.Authorities, snapshot.Now)
	if err != nil {
		return err
	}
	binding := principal.Capability.Binding
	if principal.Authority != (capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: row.CapabilityPrefix}) || principal.Capability.Subject != owner.Capability.Subject || binding.Kind != capability.BindingNode || binding.RunID != c.run || runspec.NodeID(binding.NodeID) != row.Ref.NodeID || runspec.ClaimGeneration(binding.Generation) != row.Generation || binding.Holder != row.ClaimedBy {
		return localHostClientRefusal()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("local host client is closed")
	}
	c.nodes[string(row.Ref.NodeID)] = localNodeBearer{raw: raw, prefix: row.CapabilityPrefix, generation: int64(row.Generation), unit: principal.Capability.UnitID}
	return nil
}

func (c *LocalHostClient) nodeTransport(ctx context.Context, ref runspec.NodeRef) (*engineClient, localNodeBearer, error) {
	if c.node != "" {
		if ref.RunID != runspec.RunID(c.run) || ref.NodeID != runspec.NodeID(c.node) {
			return nil, localNodeBearer{}, localHostClientRefusal()
		}
		return c.transport, localNodeBearer{}, c.live()
	}
	if ref.RunID != runspec.RunID(c.run) || ref.NodeID == "" {
		return nil, localNodeBearer{}, localHostClientRefusal()
	}
	c.mu.Lock()
	award, ok := c.nodes[string(ref.NodeID)]
	closed := c.closed
	c.mu.Unlock()
	if closed || !ok {
		return nil, localNodeBearer{}, localHostClientRefusal()
	}
	// safety: the controller authenticates the retained bearer against the node's current claim fence, so a write
	// needs no budgeted read first; a bearer the node no longer holds is refused there.
	transport := *c.transport
	transport.bearer = func(context.Context) (string, error) { return award.raw, c.live() }
	return &transport, award, nil
}

// RenewNode renews the node award independently of its hosting owner.
func (c *LocalHostClient) RenewNode(ctx context.Context, ref runspec.NodeRef, actor runstate.Actor, executing bool) (runstate.LeaseBeat, error) {
	transport, award, err := c.nodeTransport(ctx, ref)
	if err != nil {
		return runstate.LeaseBeat{}, err
	}
	if c.node != "" {
		award, err = c.ownAward(ctx)
		if err != nil {
			return runstate.LeaseBeat{}, err
		}
	}
	if award.unit == "" || actor.CapabilityPrefix != award.prefix || actor.Generation != runspec.ClaimGeneration(award.generation) {
		return runstate.LeaseBeat{}, localHostClientRefusal()
	}
	response, err := transport.Renew(ctx, award.unit, controllerwire.RenewalRequest{Executing: executing})
	return runstate.LeaseBeat{ExpiresAt: response.ExpiresAt, CancelRequested: response.CancelRequested, CancelReason: response.CancelReason, Watched: response.Watched, WatchedNodes: response.WatchedJobs}, err
}

// safety: an award's prefix, generation and unit never change, so a renewal reuses what Principal last read and
// spends no budgeted authentication read; the controller still authenticates the renewal itself.
func (c *LocalHostClient) ownAward(ctx context.Context) (localNodeBearer, error) {
	c.mu.Lock()
	award, ok := c.nodes[c.node]
	c.mu.Unlock()
	if ok {
		return award, nil
	}
	if _, err := c.Principal(ctx); err != nil {
		return localNodeBearer{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nodes[c.node], nil
}

// NodeController selects a retained current node bearer for execution reports and renewal.
func (c *LocalHostClient) NodeController(ctx context.Context, ref runspec.NodeRef) (controllerwire.Controller, error) {
	transport, _, err := c.nodeTransport(ctx, ref)
	if err != nil {
		return nil, err
	}
	return transport, nil
}

// Close releases retained node credentials and refuses subsequent operations.
func (c *LocalHostClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.nodes)
	c.accepted = nil
	c.verifiedRequest = nil
	c.verifiedSecrets = nil
	c.closed = true
	return nil
}

func localHostClientRefusal() error {
	return &apierr.Error{Code: hosterr.Forbidden, Message: "operation is outside the local host award"}
}

var (
	_ capability.AuthenticationReader = (*LocalHostClient)(nil)
	_ capability.BindingChecker       = (*LocalHostClient)(nil)
	_ interface {
		ReadSnapshot(context.Context, string) (runstate.RunSnapshot, error)
	} = (*LocalHostClient)(nil)
	_ interface {
		ReadNode(context.Context, runspec.NodeRef) (runstate.NodeRow, error)
	} = (*LocalHostClient)(nil)
	_ interface {
		TransitionRun(context.Context, runstate.RunTransition) (runstate.Applied, error)
	} = (*LocalHostClient)(nil)
	_ interface {
		TransitionNode(context.Context, runspec.NodeRef, runstate.Actor, runstate.NodeCommandPayload) (runstate.Applied, error)
	} = (*LocalHostClient)(nil)
)

// MayStart admits exactly the unit's persisted concurrency declarations.
func (c *LocalHostClient) MayStart(ctx context.Context, binding runstate.CapacityBinding, actor runstate.Actor) (runstate.AcquireSlotResponse, error) {
	var result runstate.AcquireSlotResponse
	if binding.RunID != c.run || c.node != "" && binding.NodeID != c.node {
		return result, localHostClientRefusal()
	}
	if err := c.live(); err != nil {
		return result, err
	}
	transport := c.transport
	if c.node != "" || actor.Kind == runstate.ActorHolder {
		var err error
		transport, _, err = c.nodeTransport(ctx, runspec.NodeRef{RunID: runspec.RunID(binding.RunID), NodeID: runspec.NodeID(binding.NodeID)})
		if err != nil {
			return result, err
		}
	}
	err := transport.request(ctx, "POST", "/api/v1/runs/{run}/local-host/may-start", "/api/v1/runs/"+url.PathEscape(c.run)+"/local-host/may-start", "", localhostwire.LocalCapacityRequest{Binding: binding}, &result)
	return result, err
}

// RelinquishStart returns a provisional burst award when local compute is busy.
func (c *LocalHostClient) RelinquishStart(ctx context.Context, binding runstate.CapacityBinding, actor runstate.Actor) error {
	if binding.RunID != c.run || binding.NodeID == "" || c.node != "" && binding.NodeID != c.node {
		return localHostClientRefusal()
	}
	if err := c.live(); err != nil {
		return err
	}
	transport, _, err := c.nodeTransport(ctx, runspec.NodeRef{RunID: runspec.RunID(binding.RunID), NodeID: runspec.NodeID(binding.NodeID)})
	if err != nil {
		return err
	}
	return transport.request(ctx, "POST", "/api/v1/runs/{run}/local-host/relinquish-start", "/api/v1/runs/"+url.PathEscape(c.run)+"/local-host/relinquish-start", "", localhostwire.LocalCapacityRequest{Binding: binding}, nil)
}

func (c *LocalHostClient) ReleaseEvaluation(ctx context.Context, ref runspec.NodeRef, actor runstate.Actor) (runstate.Applied, error) {
	var result runstate.Applied
	if string(ref.RunID) != c.run || c.node != "" || ref.NodeID == "" {
		return result, localHostClientRefusal()
	}
	if err := c.live(); err != nil {
		return result, err
	}
	err := c.transport.request(ctx, "POST", "/api/v1/runs/{run}/local-host/release-evaluation", "/api/v1/runs/"+url.PathEscape(c.run)+"/local-host/release-evaluation", "", localhostwire.LocalEvaluationRelease{NodeID: string(ref.NodeID)}, &result)
	return result, err
}

// JobDurations reads how long the run's jobs took in recent local runs of its pipeline, in milliseconds.
func (c *LocalHostClient) JobDurations(ctx context.Context, run string) (map[string]int64, error) {
	if run != c.run || c.node != "" {
		return nil, localHostClientRefusal()
	}
	var result localhostwire.LocalJobDurations
	err := c.request(ctx, "GET", "/job-durations", "", nil, &result)
	return result.DurationsMS, err
}

// OwnerDebugPause follows a selected pause using the server-derived owner authority.
func (c *LocalHostClient) OwnerDebugPause(ctx context.Context, ref runspec.NodeRef, generation int64, _ runstate.Actor, reason string) (bool, error) {
	if ref.RunID != runspec.RunID(c.run) || ref.NodeID == "" || c.node != "" {
		return false, localHostClientRefusal()
	}
	var result localhostwire.LocalDebugPauseState
	err := c.request(ctx, "POST", "/debug-pause", string(ref.NodeID), localhostwire.LocalDebugPause{Generation: generation, Reason: reason}, &result)
	return result.Released, err
}
