package logseg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

type memObjects struct {
	mu   sync.Mutex
	objs map[string][]byte
	gets []string
	view runstate.LogSegments
}

func newMemObjects() *memObjects { return &memObjects{objs: map[string][]byte{}} }

func (m *memObjects) Get(_ context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets = append(m.gets, key)
	b, ok := m.objs[key]
	if !ok {
		return nil, blob.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memObjects) ReadLogSegments(_ context.Context, _ runstate.Actor, _ blob.LogReadRequest) (runstate.LogSegments, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	view := m.view
	view.Segments = append([]runstate.Segment(nil), view.Segments...)
	return view, nil
}

func (m *memObjects) put(key string, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = bytes.Clone(body)
}

func (m *memObjects) putIfAbsent(_ context.Context, key string, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objs[key]; ok {
		return errSealed
	}
	m.objs[key] = bytes.Clone(body)
	return nil
}

func (m *memObjects) getCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.gets)
}

type memUploader struct {
	objs   *memObjects
	prefix string

	mu      sync.Mutex
	failSeg func(n int) bool
	dead    bool
	stored  chan int
}

func newMemUploader(objs *memObjects, prefix string) *memUploader {
	objs.view.Subject = keySubject("acme", "run-1", "build", 1, 1)
	return &memUploader{objs: objs, prefix: prefix, stored: make(chan int, 1024)}
}

var errUnreachable = errors.New("object store unreachable")

func (u *memUploader) PutSegment(_ context.Context, seg Segment, body []byte) error {
	u.mu.Lock()
	refuse := u.dead || (u.failSeg != nil && u.failSeg(seg.N))
	u.mu.Unlock()
	if refuse {
		return errUnreachable
	}
	key := blob.LogSegmentKey(u.prefix, seg.N)
	u.objs.mu.Lock()
	u.objs.objs[key] = bytes.Clone(body)
	var offset int64
	for _, prior := range u.objs.view.Segments {
		offset += prior.Size
	}
	u.objs.view.Segments = append(u.objs.view.Segments, runstate.Segment{Index: int64(seg.N), Offset: offset, Size: seg.Bytes, StoredBytes: seg.StoredBytes, Digest: seg.SHA256, ObjectKey: key})
	u.objs.mu.Unlock()
	u.stored <- seg.N
	return nil
}

func (u *memUploader) PutManifest(ctx context.Context, m Manifest) error {
	u.mu.Lock()
	dead := u.dead
	u.mu.Unlock()
	if dead {
		return errUnreachable
	}
	raw, err := m.Marshal()
	if err != nil {
		return err
	}
	if err := u.objs.putIfAbsent(ctx, blob.LogManifestKey(u.prefix), raw); err != nil {
		return err
	}
	u.objs.mu.Lock()
	defer u.objs.mu.Unlock()
	u.objs.view.Subject = *m.Subject
	u.objs.view.Complete = m.Status == StatusComplete
	u.objs.view.IncompleteReason = m.Reason
	return nil
}

func (u *memUploader) SealIncomplete(_ context.Context, cause error) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.dead {
		return errUnreachable
	}
	u.objs.mu.Lock()
	defer u.objs.mu.Unlock()
	u.objs.view.IncompleteReason = cause.Error()
	return nil
}

func (u *memUploader) kill() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.dead = true
}
