package logseg

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
)

type replayObject struct {
	body *observedLogBody
	key  string
	err  error
}

func (o *replayObject) Get(_ context.Context, key string) (io.ReadCloser, error) {
	o.key = key
	if o.body == nil {
		return nil, o.err
	}
	return o.body, o.err
}

func TestLogUploadReplayVerifiesExactObject(t *testing.T) {
	for _, subject := range []blob.LogSubject{jobSubject(), ownerSubject(blob.LogTrigger), ownerSubject(blob.LogPlan), ownerSubject(blob.LogEval)} {
		for _, index := range []int64{0, 1, int64(limits.MaxLogSegmentNumber)} {
			raw := []byte("immutable payload")
			sum := sha256.Sum256(raw)
			check := blob.LogUploadCheck{Subject: subject, Index: index, Size: int64(len(raw)), Digest: blob.Digest(hex.EncodeToString(sum[:]))}
			objects := &replayObject{body: &observedLogBody{Reader: bytes.NewReader(raw)}}
			verifier := UploadVerifier{Objects: objects}
			want, err := blob.LogObjectKey(subject, "r90", index)
			if err != nil {
				t.Fatal(err)
			}
			if err := verifier.Verify(t.Context(), check, want); err != nil {
				t.Fatal(err)
			}
			if objects.key != want || !objects.body.closed {
				t.Fatalf("verification key = %q, want %q, closed = %v", objects.key, want, objects.body.closed)
			}
		}
	}
}

func TestLogUploadReplayRefusals(t *testing.T) {
	for _, fault := range []string{"subject", "class", "index", "digest", "uppercase", "zero", "negative", "segment_limit", "manifest_limit", "missing", "nil_body", "read_error", "corrupt", "short", "long", "close", "cancelled"} {
		t.Run(fault, func(t *testing.T) {
			raw := []byte("immutable payload")
			sum := sha256.Sum256(raw)
			check := blob.LogUploadCheck{Subject: jobSubject(), Index: 1, Size: int64(len(raw)), Digest: blob.Digest(hex.EncodeToString(sum[:]))}
			objects := &replayObject{body: &observedLogBody{Reader: bytes.NewReader(raw)}}
			key := jobSegmentKey
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch fault {
			case "subject":
				check.Subject.RunID = "other"
			case "class":
				key = strings.Replace(key, "r90", "r090", 1)
			case "index":
				check.Index = int64(limits.MaxLogSegmentNumber) + 1
			case "digest":
				check.Digest = "invalid"
			case "uppercase":
				check.Digest = blob.Digest(strings.ToUpper(string(check.Digest)))
			case "zero":
				check.Size = 0
			case "negative":
				check.Index = -1
			case "segment_limit":
				check.Size = limits.LogSegmentUploadBytes + 1
			case "manifest_limit":
				check.Index, check.Size = 0, limits.LogManifestBytes+1
				key = strings.Replace(key, "seg-000001.ndjson.gz", "manifest.json", 1)
			case "missing":
				objects.err = blob.ErrNotFound
				objects.body = nil
			case "nil_body":
				objects.body = nil
			case "read_error":
				objects.err = errors.New("object read refused")
			case "corrupt":
				objects.body.Reader = bytes.NewReader(bytes.Repeat([]byte{'x'}, len(raw)))
			case "short":
				objects.body.Reader = bytes.NewReader(raw[:len(raw)-1])
			case "long":
				objects.body.Reader = bytes.NewReader(append(raw, 'x'))
			case "close":
				objects.body.err = errors.New("close failed")
			case "cancelled":
				cancel()
			}
			err := (UploadVerifier{Objects: objects}).Verify(ctx, check, key)
			if err == nil {
				t.Fatal("invalid replay succeeded")
			}
			if fault == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation = %v", err)
			}
			if objects.key != "" && objects.body != nil && !objects.body.closed {
				t.Fatal("replay leaked an object stream")
			}
		})
	}
}
