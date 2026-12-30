package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

type stalledBlobStore struct{ blob.Store }

func (stalledBlobStore) Put(ctx context.Context, _ blob.PutRequest) (blob.Receipt, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		return blob.Receipt{}, errors.New("upload has no deadline")
	}
	<-ctx.Done()
	return blob.Receipt{}, ctx.Err()
}

func TestPublicationBoundsAStalledUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempt := runspec.AttemptIdentity{Team: "a", RunID: "run", NodeID: "job", Attempt: 1, Generation: 1}
		open := func(context.Context, blob.Digest) (io.ReadCloser, int64, error) {
			return io.NopCloser(bytes.NewReader(nil)), 0, nil
		}
		selected := blob.RecordLookupResult{Record: blob.Record{Digest: blob.Digest(strings.Repeat("0", 64))}}
		_, err := publishLocalRecord(t.Context(), stalledBlobStore{}, nil, blob.Authority{}, attempt, open, selected)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stalled upload = %v, want its own deadline", err)
		}
	})
}
