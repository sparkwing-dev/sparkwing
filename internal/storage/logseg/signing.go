package logseg

import (
	"context"
	"fmt"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
)

// LogPutSigner issues PUT-only URLs bound to exact bytes and their required
// headers. Existing bytes must be preserved. A precondition failure grants no
// proof that the object matches the retried payload.
type LogPutSigner interface {
	SignLogPut(ctx context.Context, key string, size int64, digest blob.Digest, expiry time.Time) (string, map[string]string, error)
}

// Signer assembles one storage URL after controller authorization; the caller
// supplies the slot's stored object key. Now defaults to time.Now.
// Expires, when set, is the slot's fixed upload deadline; otherwise the URL
// lasts limits.LogUploadURLTTL.
type Signer struct {
	Objects LogPutSigner
	Now     func() time.Time
	Expires time.Time
}

// Sign returns one immutable segment or final-manifest slot for the requested
// bytes. It neither authenticates a writer nor selects retention from current standing.
func (s Signer) Sign(ctx context.Context, request blob.LogSigningRequest, key string) (blob.LogUploadURL, error) {
	if err := ctx.Err(); err != nil {
		return blob.LogUploadURL{}, err
	}
	if s.Objects == nil {
		return blob.LogUploadURL{}, fmt.Errorf("logseg: signing requires objects")
	}
	subject := cloneSubject(request.Subject)
	class, err := blob.LogKeyClass(subject, request.Index, key)
	if err != nil {
		return blob.LogUploadURL{}, err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	slot := blob.LogUploadURL{Subject: subject, RetentionClass: class, Index: request.Index, ExpiresAt: now().Add(limits.LogUploadURLTTL)}
	if !s.Expires.IsZero() {
		slot.ExpiresAt = s.Expires
	}
	slot.URL, slot.Headers, err = s.Objects.SignLogPut(ctx, key, request.Size, request.Digest, slot.ExpiresAt)
	if err != nil {
		return blob.LogUploadURL{}, err
	}
	return slot, nil
}
