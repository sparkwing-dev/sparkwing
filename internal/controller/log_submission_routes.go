package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/storage/logseg"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type logSubmissionObjects interface {
	logseg.LogPutSigner
	logseg.SegmentObjects
}

func (s *Server) logSubmissionEndpoints(e *EngineController) []controllerwire.Endpoint {
	return []controllerwire.Endpoint{
		{Method: "POST", Pattern: "/api/v1/runs/{run}/jobs/{job}/logs", Decode: runSelectorTarget, ResolveTarget: e.resolveRunSelector, Handle: s.handleLiveLogSubmission},
		{Method: "POST", Pattern: "/api/v1/runs/{run}/jobs/{job}/log-segments", Decode: runSelectorTarget, ResolveTarget: e.resolveRunSelector, Handle: s.handleLogSigning},
		{Method: "POST", Pattern: "/api/v1/runs/{run}/jobs/{job}/log-manifest", Decode: runSelectorTarget, ResolveTarget: e.resolveRunSelector, Handle: s.handleLogCommit},
		{Method: "POST", Pattern: "/api/v1/claims/{claim}/logs", Decode: claimIDTarget, ResolveTarget: ownUnitTarget, Handle: s.handleLiveLogSubmission},
		{Method: "POST", Pattern: "/api/v1/claims/{claim}/log-segments", Decode: claimIDTarget, ResolveTarget: ownUnitTarget, Handle: s.handleLogSigning},
		{Method: "POST", Pattern: "/api/v1/claims/{claim}/log-manifest", Decode: claimIDTarget, ResolveTarget: ownUnitTarget, Handle: s.handleLogCommit},
	}
}

func (s *Server) submissionObjects() (logSubmissionObjects, error) {
	if s.dataController != nil {
		if objects, ok := s.dataController.Objects.(logSubmissionObjects); ok {
			return objects, nil
		}
	}
	return nil, &apierr.Error{Code: hosterr.Unavailable, Message: "log storage is not configured"}
}

func (s *Server) logSubmission(r *http.Request, a capability.Authorized, proposed blob.LogSubject) (*store.Tenant, blob.LogSubject, error) {
	subject := blob.LogSubject{Team: a.Target.Team, RunID: a.Target.RunID}
	if r.PathValue("job") != "" {
		subject.Kind = blob.LogJobAttempt
		if proposed.Attempt != nil {
			// safety: the store checks the submitted attempt against the current writer fence.
			subject.Attempt = &runspec.AttemptIdentity{
				Team: a.Target.Team, RunID: a.Target.RunID, NodeID: a.Target.NodeID,
				Attempt: proposed.Attempt.Attempt, Generation: proposed.Attempt.Generation,
			}
			if a.Principal.Capability.Unit == capability.UnitNode {
				subject.Attempt.Generation = a.Binding.Generation
			}
		}
	} else {
		c := a.Principal.Capability
		if c.Unit != capability.UnitTrigger && c.Unit != capability.UnitPlan && c.Unit != capability.UnitEval {
			return nil, subject, invalidEngineBody("claim logs require an owner unit")
		}
		subject.Kind = blob.LogOwnerUnit
		subject.Unit = &blob.LogUnit{Kind: blob.LogUnitKind(c.Unit), Generation: a.Target.UnitGeneration}
		if c.Unit == capability.UnitEval {
			subject.Unit.Source = &blob.LogSource{NodeID: a.Target.UnitSourceNodeID, Generation: a.Target.UnitSourceGeneration}
		}
	}
	if err := subject.Validate(); err != nil || !reflect.DeepEqual(subject, proposed) {
		return nil, subject, invalidEngineBody("log subject differs from authorized unit")
	}
	tenant, err := s.reportingTenant(r, a)
	return tenant, subject, err
}

func logActor(a capability.Authorized, subject blob.LogSubject) runstate.Actor {
	actor := engineActor(a)
	if subject.Unit != nil && subject.Unit.Kind == blob.LogEval {
		actor.Generation = runspec.ClaimGeneration(subject.Unit.Generation)
	}
	return actor
}

func (s *Server) handleLogSigning(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body blob.LogSigningRequest
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	limit := limits.LogSegmentUploadBytes
	if body.Index == 0 {
		limit = limits.LogManifestBytes
	}
	switch {
	case body.Index < 0 || body.Index > int64(limits.MaxLogSegmentNumber):
		return invalidEngineBody(fmt.Sprintf("invalid log upload index %d; it must be 0 to %d", body.Index, limits.MaxLogSegmentNumber))
	case body.Size < 1 || body.Size > limit:
		return invalidEngineBody(fmt.Sprintf("invalid size %d for log upload %d; it must be 1 to %d bytes", body.Size, body.Index, limit))
	case !body.Digest.Valid():
		return invalidEngineBody(fmt.Sprintf("invalid digest %.80q for log upload %d; it must be a lowercase hexadecimal SHA-256", body.Digest, body.Index))
	}
	tenant, subject, err := s.logSubmission(r, a, body.Subject)
	if err != nil {
		return engineLookupError(err)
	}
	// safety: the slot's bytes pass the storage rule before any URL exists, so a team at its limit gets none.
	opened, err := tenant.OpenLogSlot(r.Context(), subject, logActor(a, subject), body.Index, body.Size)
	if err != nil {
		return storageGrowthRefusal(err)
	}
	if opened.Committed {
		writeJSON(w, http.StatusOK, blob.LogUploadURL{Subject: subject, RetentionClass: opened.RetentionClass, Index: body.Index, Committed: true})
		return nil
	}
	objects, err := s.submissionObjects()
	if err != nil {
		return err
	}
	// safety: the URL carries the slot's first admitted size and upload deadline, so signing again can never store
	// more or upload later.
	body.Size = opened.Size
	slot, err := (logseg.Signer{Objects: objects, Expires: opened.UploadExpires}).Sign(r.Context(), body, opened.ObjectKey)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, slot)
	return nil
}

type logCommitRequest struct {
	Subject          blob.LogSubject      `json:"subject"`
	Segments         []runstate.Segment   `json:"segments"`
	Final            bool                 `json:"final"`
	Manifest         *blob.LogUploadCheck `json:"manifest,omitempty"`
	IncompleteReason string               `json:"incomplete_reason,omitempty"`
}

type proposedLogSegments struct{ view runstate.LogSegments }

func (p proposedLogSegments) ReadLogSegments(context.Context, runstate.Actor, blob.LogReadRequest) (runstate.LogSegments, error) {
	return p.view, nil
}

func (s *Server) handleLogCommit(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body logCommitRequest
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	tenant, subject, err := s.logSubmission(r, a, body.Subject)
	if err != nil {
		return engineLookupError(err)
	}
	actor := logActor(a, subject)
	if body.Manifest != nil && (!body.Final || body.Manifest.Index != 0) {
		return invalidEngineBody("invalid manifest check")
	}
	indexes := make([]int64, 0, len(body.Segments)+1)
	for _, segment := range body.Segments {
		if segment.Index < 1 || segment.Index > int64(limits.MaxLogSegmentNumber) {
			return invalidEngineBody(fmt.Sprintf("invalid segment index %d; it must be 1 to %d", segment.Index, limits.MaxLogSegmentNumber))
		}
		indexes = append(indexes, segment.Index)
	}
	if body.Manifest != nil {
		indexes = append(indexes, 0)
	}
	class, keys, err := tenant.PrepareLogCommit(r.Context(), subject, actor, indexes)
	if err != nil {
		return engineLookupError(err)
	}
	for i := range body.Segments {
		body.Segments[i].ObjectKey = keys[body.Segments[i].Index]
	}
	// safety: a create-only PUT refused with 412 proves only that the key exists, so every commit verifies the
	// stored bytes it records before the store accepts them.
	if len(body.Segments) > 0 || body.Manifest != nil {
		objects, err := s.submissionObjects()
		if err != nil {
			return err
		}
		if len(body.Segments) > 0 {
			reader := logseg.CommittedReader{Objects: objects, Records: proposedLogSegments{runstate.LogSegments{Subject: subject, Segments: body.Segments}}}
			offset := body.Segments[0].Offset
			if _, err := reader.Read(r.Context(), actor, blob.LogReadRequest{Subject: subject, Offset: offset}, io.Discard); err != nil {
				return dataRouteError(err)
			}
		}
		if body.Manifest != nil {
			check := *body.Manifest
			check.Subject = subject
			if err := (logseg.UploadVerifier{Objects: objects}).Verify(r.Context(), check, keys[0]); err != nil {
				return dataRouteError(err)
			}
		}
	}
	commit := store.SegmentCommit{Subject: subject, Actor: actor, Segments: body.Segments, Final: body.Final, IncompleteReason: body.IncompleteReason, RetentionClass: class}
	if err := tenant.RecordSegments(r.Context(), commit); err != nil {
		return engineLookupError(err)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"recorded": true})
	return nil
}

func (s *Server) handleLiveLogSubmission(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body struct {
		Subject blob.LogSubject `json:"subject"`
		Offset  int64           `json:"offset"`
		Data    []byte          `json:"data"`
	}
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	if body.Offset < 0 || int64(len(body.Data)) > limits.LogSegmentBytes {
		return invalidEngineBody("invalid live log range")
	}
	tenant, subject, err := s.logSubmission(r, a, body.Subject)
	if err != nil {
		return engineLookupError(err)
	}
	if _, err := tenant.PrepareLogWrite(r.Context(), subject, logActor(a, subject)); err != nil {
		return engineLookupError(err)
	}
	encoded, err := json.Marshal(subject)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(encoded)
	node := hex.EncodeToString(sum[:])
	if subject.Attempt != nil {
		node = subject.Attempt.NodeID
	}
	if s.liveLogs == nil {
		return &apierr.Error{Code: hosterr.Unavailable, Message: "log storage is not configured"}
	}
	attemptID := hex.EncodeToString(sum[:])
	if subject.Attempt != nil {
		attemptID = store.LiveLogAttempt(subject.Attempt.Attempt, subject.Attempt.Generation)
	}
	s.liveLogs.appendAt(subject.RunID, node, attemptID, body.Offset, body.Data)
	writeJSON(w, http.StatusOK, map[string]any{"watched": s.liveLogs.watched(subject.RunID, node)})
	return nil
}

var (
	_ logSubmissionObjects = (*blob.Filesystem)(nil)
	_ logSubmissionObjects = (*blob.S3)(nil)
)

// storageGrowthRefusal answers a write the storage rule refused with its limit or funding reason. The native
// uploader keeps the segment and retries it, so the refusal clears once the team has room.
func storageGrowthRefusal(err error) error {
	var held *store.InsufficientCreditsError
	switch {
	case errors.As(err, &held):
		return creditsRefusal(held)
	case errors.Is(err, store.ErrStorageQuota):
		return &apierr.Error{Code: hosterr.QuotaExceeded, Message: err.Error()}
	case errors.Is(err, store.ErrInsufficientCredits):
		return &apierr.Error{Code: hosterr.InsufficientCredit, Message: err.Error(), Details: map[string]any{"reason": creditsRefusedCode}}
	default:
		return engineLookupError(err)
	}
}
