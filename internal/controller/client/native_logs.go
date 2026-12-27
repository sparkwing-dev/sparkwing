package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"reflect"
	"strconv"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/storage/logseg"
)

type nativeLogUploader struct {
	transport     *engineClient
	subject       blob.LogSubject
	pattern, path string
	segments      []runstate.Segment
}

// LogUploader publishes shared log segments through authenticated signing and record commits.
func (c *LocalHostClient) LogUploader(ctx context.Context, principal capability.Principal, subject blob.LogSubject) (logseg.Uploader, error) {
	if err := subject.Validate(); err != nil {
		return nil, err
	}
	if subject.RunID != c.run || subject.Team != principal.Capability.Team {
		return nil, localHostClientRefusal()
	}
	if err := c.live(); err != nil {
		return nil, err
	}
	// Log tails outlive the execution lease. Select the committed bearer here;
	// each signing and record request still authenticates its current log fence.
	transport := c.transport
	raw, err := transport.bearer(ctx)
	if err != nil {
		return nil, err
	}
	if sha256.Sum256([]byte(raw)) != principal.Capability.Digest {
		c.mu.Lock()
		award, ok := c.nodes[principal.Capability.Binding.NodeID]
		c.mu.Unlock()
		if !ok || principal.Capability.Unit != capability.UnitNode || award.prefix != principal.Capability.Prefix || award.generation != principal.Capability.Binding.Generation || sha256.Sum256([]byte(award.raw)) != principal.Capability.Digest {
			return nil, localHostClientRefusal()
		}
		copy := *transport
		copy.bearer = func(context.Context) (string, error) { return award.raw, c.live() }
		transport = &copy
	}
	if principal.Capability.Binding.RunID != c.run || c.node != "" && principal.Capability.Binding.NodeID != c.node {
		return nil, localHostClientRefusal()
	}
	pattern, path := "/api/v1/claims/{claim}", "/api/v1/claims/"+url.PathEscape(principal.Capability.UnitID)
	if subject.Attempt != nil {
		b, attempt := principal.Capability.Binding, subject.Attempt
		if principal.Capability.Unit != capability.UnitNode || attempt.NodeID != b.NodeID || attempt.Generation != b.Generation || attempt.Attempt != b.Attempt {
			return nil, localHostClientRefusal()
		}
		pattern, path = "/api/v1/runs/{run}/jobs/{job}", "/api/v1/runs/"+url.PathEscape(c.run)+"/jobs/"+url.PathEscape(attempt.NodeID)
	} else if subject.Unit == nil || string(subject.Unit.Kind) != string(principal.Capability.Unit) {
		return nil, localHostClientRefusal()
	}
	return &nativeLogUploader{transport: transport, subject: subject, pattern: pattern, path: path}, nil
}

func (u *nativeLogUploader) signed(ctx context.Context, index int64, body []byte) (blob.LogUploadURL, error) {
	var slot blob.LogUploadURL
	sum := sha256.Sum256(body)
	request := blob.LogSigningRequest{Subject: u.subject, Index: index, Size: int64(len(body)), Digest: blob.Digest(hex.EncodeToString(sum[:]))}
	err := u.transport.request(ctx, "POST", u.pattern+"/log-segments", u.path+"/log-segments", "", request, &slot)
	if err == nil && (!reflect.DeepEqual(slot.Subject, u.subject) || slot.Index != index) {
		err = dataProtocolError("log signing response differs from requested subject or segment")
	}
	return slot, err
}

// put uploads one slot's object before the slot's fixed upload deadline (STORE-DATA.md, log slot accounting). A
// create-only refusal (HTTP 412) follows a PUT whose response was lost; it proves nothing about the bytes, so put
// reports success and the commit that follows verifies the stored object.
func (u *nativeLogUploader) put(ctx context.Context, index int64, slot blob.LogUploadURL, body []byte) error {
	target, headers, expiry := slot.URL, slot.Headers, slot.ExpiresAt
	if err := validateDataTransfer(controllerwire.DataSignedTransfer{URL: target, Headers: headers, ExpiresAt: expiry}); err != nil {
		return err
	}
	if timeout := u.transport.http.Timeout; timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	renew := func(ctx context.Context) (blob.SignedTransfer, error) {
		fresh, err := u.signed(ctx, index, body)
		if err != nil {
			return blob.SignedTransfer{}, err
		}
		if fresh.Committed {
			return blob.SignedTransfer{}, blob.ErrPreconditionFailed
		}
		return blob.SignedTransfer{URL: fresh.URL, Headers: fresh.Headers, ExpiresAt: fresh.ExpiresAt, Size: int64(len(body))}, nil
	}
	response, err := blob.Upload(ctx, blob.TransferClient{Transport: u.transport.http.Transport}, blob.SignedTransfer{URL: target, Headers: headers, ExpiresAt: expiry, Size: int64(len(body))}, bytes.NewReader(body), renew)
	if errors.Is(err, blob.ErrPreconditionFailed) {
		return nil
	}
	if err != nil {
		return err
	}
	_, readErr := io.Copy(io.Discard, response)
	return errors.Join(readErr, response.Close())
}

func (u *nativeLogUploader) PutSegment(ctx context.Context, segment logseg.Segment, body []byte) error {
	slot, err := u.signed(ctx, int64(segment.N), body)
	if err != nil {
		return err
	}
	// safety: a committed slot means an earlier commit succeeded and only its acknowledgement was lost. Re-signing
	// keeps the slot's first deadline and is refused after it, so a retry never extends upload authority.
	if !slot.Committed {
		if err := u.put(ctx, int64(segment.N), slot, body); err != nil {
			return err
		}
	}
	var offset int64
	for _, previous := range u.segments {
		if previous.Index == int64(segment.N) {
			if previous.Digest == segment.SHA256 && previous.StoredBytes == segment.StoredBytes {
				return nil
			}
			return blob.ErrIntegrity
		}
		offset += previous.Size
	}
	key, err := blob.LogObjectKey(u.subject, slot.RetentionClass, int64(segment.N))
	if err != nil {
		return err
	}
	row := runstate.Segment{Index: int64(segment.N), Offset: offset, Size: segment.Bytes, StoredBytes: segment.StoredBytes, Digest: segment.SHA256, ObjectKey: key}
	if !slot.Committed {
		if err := u.commit(ctx, []runstate.Segment{row}, nil, false, ""); err != nil {
			return err
		}
	}
	u.segments = append(u.segments, row)
	return nil
}

func (u *nativeLogUploader) PutManifest(ctx context.Context, manifest logseg.Manifest) error {
	if manifest.Subject == nil || !reflect.DeepEqual(*manifest.Subject, u.subject) {
		return blob.ErrIntegrity
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	slot, err := u.signed(ctx, 0, body)
	if err != nil || slot.Committed {
		return err
	}
	if err := u.put(ctx, 0, slot, body); err != nil {
		return err
	}
	reason := ""
	if manifest.Status != logseg.StatusComplete {
		reason = manifest.Reason
	}
	sum := sha256.Sum256(body)
	check := &blob.LogUploadCheck{Subject: u.subject, Size: int64(len(body)), Digest: blob.Digest(hex.EncodeToString(sum[:]))}
	return u.commit(ctx, u.segments, check, true, reason)
}

// SealIncomplete commits the final record without a manifest object.
func (u *nativeLogUploader) SealIncomplete(ctx context.Context, cause error) error {
	// safety: the controller reads back every segment a commit names, so naming the recorded ones here would fail
	// the seal whenever storage also fails reads.
	return u.commit(ctx, nil, nil, true, logseg.UploadFailureReason(cause))
}

// commit records segments, and seals the stream once the controller verifies the stored manifest. It is
// idempotent, so a retry after a lost acknowledgement replays it.
func (u *nativeLogUploader) commit(ctx context.Context, segments []runstate.Segment, manifest *blob.LogUploadCheck, final bool, reason string) error {
	var result struct {
		Recorded bool `json:"recorded"`
	}
	body := struct {
		Subject          blob.LogSubject      `json:"subject"`
		Segments         []runstate.Segment   `json:"segments"`
		Final            bool                 `json:"final"`
		Manifest         *blob.LogUploadCheck `json:"manifest,omitempty"`
		IncompleteReason string               `json:"incomplete_reason,omitempty"`
	}{u.subject, segments, final, manifest, reason}
	err := u.transport.request(ctx, "POST", u.pattern+"/log-manifest", u.path+"/log-manifest", "", body, &result)
	if err == nil && !result.Recorded {
		err = dataProtocolError("log segment commit was not acknowledged: " + strconv.FormatBool(final))
	}
	return err
}
