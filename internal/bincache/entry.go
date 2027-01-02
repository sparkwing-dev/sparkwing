package bincache

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

const (
	pipelineCacheSchema      = "v1"
	maxCacheDiscoveryEntries = 4096
)

var removeCacheEntry = os.RemoveAll

type PruneOptions struct {
	Root string

	RemoveBytes int64

	ReclaimEntries int
	MaxEntries     int
}

type PruneResult struct {
	ObservedBytes       int64 `json:"observed_bytes"`
	LogicalRemovedBytes int64 `json:"logical_removed_bytes"`

	ExaminedEntries      int  `json:"examined_entries"`
	ReclaimedEntries     int  `json:"reclaimed_entries"`
	ActiveSkippedEntries int  `json:"active_skipped_entries"`
	BusySkippedEntries   int  `json:"busy_skipped_entries"`
	PruneBusy            bool `json:"prune_busy"`
	GoalSatisfied        bool `json:"goal_satisfied"`

	WorkBoundExhausted bool `json:"work_bound_exhausted"`
}

type CacheStatus struct {
	ObservedBytes      int64 `json:"observed_bytes"`
	EntryCount         int   `json:"entry_count"`
	ActiveEntries      int   `json:"active_entries"`
	ActiveBytes        int64 `json:"active_bytes"`
	BusyEntries        int   `json:"busy_entries"`
	DiscoveryExhausted bool  `json:"discovery_exhausted"`
}

func Prune(ctx context.Context, opts PruneOptions) (result PruneResult, err error) {
	if opts.RemoveBytes <= 0 && opts.ReclaimEntries <= 0 {
		return result, errors.New("a positive logical byte or entry goal is required")
	}
	if opts.MaxEntries <= 0 {
		return result, errors.New("max entries must be greater than zero")
	}
	root := opts.Root
	if root == "" {
		root = filepath.Dir(CacheRoot())
	}
	coordinator, acquired, err := tryLockPath(pruneLockPath(root))
	if err != nil {
		return result, err
	}
	if !acquired {
		result.PruneBusy = true
		return result, nil
	}
	defer func() { err = errors.Join(err, cacheUnlock(coordinator), coordinator.Close()) }()

	candidates, managedExhausted, err := cacheCandidatesBounded(ctx, root, maxCacheDiscoveryEntries)
	if err != nil {
		return result, err
	}
	var pruneErr error
	for _, candidate := range candidates {
		if result.ExaminedEntries >= opts.MaxEntries || pruneGoalSatisfied(result, opts) {
			break
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		dir := entryDir(root, candidate.key)
		writer, acquired, lockErr := tryLockPath(writerLockPath(root, candidate.key))
		if lockErr != nil {
			return result, lockErr
		}
		if !acquired {
			result.ExaminedEntries++
			result.BusySkippedEntries++
			continue
		}
		size, sizeErr := treeSizeContext(ctx, dir)
		if os.IsNotExist(sizeErr) {
			if closeErr := errors.Join(cacheUnlock(writer), writer.Close()); closeErr != nil {
				return result, closeErr
			}
			continue
		}
		if sizeErr != nil {
			_ = cacheUnlock(writer)
			_ = writer.Close()
			return result, sizeErr
		}
		result.ObservedBytes += size
		if info, statErr := os.Stat(dir); statErr != nil {
			_ = cacheUnlock(writer)
			_ = writer.Close()
			return result, statErr
		} else if info.ModTime().UnixNano() > candidate.modTime {
			result.ExaminedEntries++
			result.BusySkippedEntries++
			if closeErr := errors.Join(cacheUnlock(writer), writer.Close()); closeErr != nil {
				return result, closeErr
			}
			continue
		}
		lease, acquired, lockErr := tryLockPath(leaseLockPath(root, candidate.key))
		if lockErr != nil {
			_ = cacheUnlock(writer)
			_ = writer.Close()
			return result, lockErr
		}
		if !acquired {
			result.ExaminedEntries++
			result.ActiveSkippedEntries++
			if closeErr := errors.Join(cacheUnlock(writer), writer.Close()); closeErr != nil {
				return result, closeErr
			}
			continue
		}
		result.ExaminedEntries++
		removeErr := removeCacheEntry(dir)
		closeErr := errors.Join(cacheUnlock(lease), lease.Close(), cacheUnlock(writer), writer.Close())
		if removeErr != nil || closeErr != nil {
			pruneErr = errors.Join(pruneErr, removeErr, closeErr)
			continue
		}
		result.ReclaimedEntries++
		result.LogicalRemovedBytes += size
	}
	result.GoalSatisfied = pruneGoalSatisfied(result, opts)
	result.WorkBoundExhausted = !result.GoalSatisfied &&
		(managedExhausted || result.ExaminedEntries >= opts.MaxEntries)
	return result, pruneErr
}

func pruneGoalSatisfied(result PruneResult, opts PruneOptions) bool {
	removedSatisfied := opts.RemoveBytes <= 0 || result.LogicalRemovedBytes >= opts.RemoveBytes
	entriesSatisfied := opts.ReclaimEntries <= 0 || result.ReclaimedEntries >= opts.ReclaimEntries
	return removedSatisfied && entriesSatisfied
}

func Status(ctx context.Context, root string) (status CacheStatus, err error) {
	if root == "" {
		root = filepath.Dir(CacheRoot())
	}
	candidates, exhausted, err := cacheCandidatesBounded(ctx, root, maxCacheDiscoveryEntries)
	if err != nil {
		return status, err
	}
	status.DiscoveryExhausted = exhausted
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return status, err
		}
		dir := entryDir(root, candidate.key)
		writer, acquired, err := tryLockPath(writerLockPath(root, candidate.key))
		if err != nil {
			return status, err
		}
		if !acquired {
			status.BusyEntries++
			continue
		}
		size, sizeErr := treeSizeContext(ctx, dir)
		if os.IsNotExist(sizeErr) {
			if closeErr := errors.Join(cacheUnlock(writer), writer.Close()); closeErr != nil {
				return status, closeErr
			}
			continue
		}
		if sizeErr != nil {
			_ = cacheUnlock(writer)
			_ = writer.Close()
			return status, sizeErr
		}
		status.EntryCount++
		status.ObservedBytes += size
		lease, acquired, lockErr := tryLockPath(leaseLockPath(root, candidate.key))
		if lockErr != nil {
			_ = cacheUnlock(writer)
			_ = writer.Close()
			return status, lockErr
		}
		if !acquired {
			status.ActiveEntries++
			status.ActiveBytes += size
		} else if closeErr := errors.Join(cacheUnlock(lease), lease.Close()); closeErr != nil {
			_ = cacheUnlock(writer)
			_ = writer.Close()
			return status, closeErr
		}
		if closeErr := errors.Join(cacheUnlock(writer), writer.Close()); closeErr != nil {
			return status, closeErr
		}
	}
	return status, nil
}

func entryDir(root, key string) string {
	return filepath.Join(root, "entries", key)
}

func writerLockPath(root, key string) string {
	return filepath.Join(root, "writers", key+".lock")
}

func leaseLockPath(root, key string) string {
	return filepath.Join(root, "locks", key+".lease.lock")
}

func pruneLockPath(root string) string {
	return filepath.Join(root, "locks", "prune.lock")
}

func tryLockPath(path string) (*os.File, bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	acquired, err := tryCacheLock(file)
	if err != nil {
		_ = file.Close()
		return nil, false, err
	}
	if !acquired {
		_ = file.Close()
		return nil, false, nil
	}
	return file, true, nil
}

type cacheCandidate struct {
	key     string
	modTime int64
}

func cacheCandidatesBounded(ctx context.Context, root string, limit int) ([]cacheCandidate, bool, error) {
	entries, exhausted, err := readDirBounded(ctx, filepath.Join(root, "entries"), limit)
	if err != nil {
		return nil, false, err
	}
	candidates := make([]cacheCandidate, 0, len(entries))
	for _, dir := range entries {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if !dir.IsDir() {
			continue
		}
		info, err := dir.Info()
		if err != nil {
			return nil, false, err
		}
		candidates = append(candidates, cacheCandidate{key: dir.Name(), modTime: info.ModTime().UnixNano()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].modTime == candidates[j].modTime {
			return candidates[i].key < candidates[j].key
		}
		return candidates[i].modTime < candidates[j].modTime
	})
	return candidates, exhausted, nil
}

func treeSizeContext(ctx context.Context, root string) (int64, error) {
	var size int64
	err := filepath.WalkDir(root, func(_ string, dir fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if dir.IsDir() {
			return nil
		}
		info, err := dir.Info()
		if err != nil {
			return err
		}
		size += info.Size()
		return nil
	})
	return size, err
}

func readDirBounded(ctx context.Context, path string, limit int) ([]os.DirEntry, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if limit <= 0 {
		return nil, false, nil
	}
	dir, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	entries, readErr := dir.ReadDir(limit + 1)
	closeErr := dir.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, false, errors.Join(readErr, closeErr)
	}
	if closeErr != nil {
		return nil, false, closeErr
	}
	exhausted := len(entries) > limit
	if exhausted {
		entries = entries[:limit]
	}
	return entries, exhausted, nil
}
