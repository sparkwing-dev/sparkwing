package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
)

// safety: a write inside the timestamp tick the hash read in would keep both times, so a file changed this
// recently is hashed every time.
const stampSettle = 2 * time.Second

type fileStamp struct {
	device, inode uint64
	size          int64
	modified      int64
	changed       int64
}

type fileStamper func(*os.File) (fileStamp, bool)

func defaultStamper(file *os.File) (fileStamp, bool) {
	return openFileStamp(file, time.Now())
}

// safety: a value that is not a boolean turns full verification on.
func fullVerificationForced() bool {
	value := os.Getenv("SPARKWING_ENGINE_FULL_VERIFY")
	if value == "" {
		return false
	}
	on, err := strconv.ParseBool(value)
	return on || err != nil
}

type fileMemo struct {
	mu     sync.Mutex
	stamp  fileStamp
	digest string
}

// safety: an unchanged identity stands in for the bytes, weaker than hashing each time. It catches rewrites,
// renames, truncation and restored modification times, because the kernel moves the change time and only privilege
// can set it back. See docs/engine-policy.md#engine-reuse-within-a-process for what it misses and the kill switch.
func (m *fileMemo) sum(ctx context.Context, path, want string, stamp fileStamper) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	if fullVerificationForced() {
		stamp = nil
	}
	var before fileStamp
	settled := false
	if stamp != nil {
		before, settled = stamp(file)
	}
	m.mu.Lock()
	// safety: misses same-user edits that leave the change time alone: shared-mapping writes (never timed on tmpfs,
	// elsewhere only the first after writeback), a privileged clock change, or a swap before a later open by path.
	if settled && m.digest != "" && m.digest == want && m.stamp == before {
		m.mu.Unlock()
		return want, ctx.Err()
	}
	m.mu.Unlock()
	digest, err := hashFile(ctx, file)
	if err != nil {
		return "", err
	}
	// safety: only an identity that held across the whole read, for bytes that matched, can stand in for them later.
	if settled && digest == want {
		if after, ok := stamp(file); ok && after == before {
			m.mu.Lock()
			m.stamp, m.digest = before, digest
			m.mu.Unlock()
		}
	}
	return digest, nil
}

func hashFile(ctx context.Context, file io.Reader) (string, error) {
	hash := sha256.New()
	_, err := io.Copy(hash, file)
	if err := errors.Join(err, ctx.Err()); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type retainedMemoKey struct {
	path   string
	pin    engineid.Pin
	target releaseasset.Target
}

var retainedMemos struct {
	sync.Mutex
	entries map[retainedMemoKey]*fileMemo
}

func retainedMemo(path string, pin engineid.Pin, target releaseasset.Target) *fileMemo {
	key := retainedMemoKey{path: path, pin: pin, target: target}
	retainedMemos.Lock()
	defer retainedMemos.Unlock()
	memo := retainedMemos.entries[key]
	if memo == nil {
		if retainedMemos.entries == nil {
			retainedMemos.entries = make(map[retainedMemoKey]*fileMemo)
		}
		memo = &fileMemo{}
		retainedMemos.entries[key] = memo
	}
	return memo
}
