package source

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

const (
	runCheckoutCommitFile = "accepted-commit"
	runJobCheckout        = "committed-source"
	runPipelineCheckout   = "pipeline-source"
	runCheckoutStaging    = "revision-"
)

func readRunCheckoutCommit(root string) (string, error) {
	path := filepath.Join(root, runCheckoutCommitFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read run checkout commit: %w", err)
	}
	commit := string(data)
	if !runspec.IsCommitID(commit) {
		return "", fmt.Errorf("%s does not hold a commit ID", path)
	}
	return commit, nil
}

func runCheckoutPath(runs, run string, pipeline bool) (string, error) {
	control := strings.IndexFunc(run, func(r rune) bool { return r < 0x20 || r == 0x7f })
	if !filepath.IsLocal(run) || run == "." || strings.ContainsAny(run, `/\`) || control >= 0 {
		return "", fmt.Errorf("invalid run checkout identifier %q", run)
	}
	if !filepath.IsAbs(runs) {
		return "", errors.New("run root must be absolute")
	}
	name := runJobCheckout
	if pipeline {
		name = runPipelineCheckout
	}
	return filepath.Join(runs, run, name), nil
}

func publishedRunCheckout(root string) (bool, error) {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("run checkout %s is not a directory", root)
	}
	return true, nil
}

func acquireRunCheckout(ctx context.Context, root string, materialize func(string) error) (_ string, err error) {
	if published, err := publishedRunCheckout(root); err != nil || published {
		return root, err
	}
	runDir := filepath.Dir(root)
	if err := fssecure.EnsureDir(filepath.Dir(runDir)); err != nil {
		return "", err
	}
	if err := fssecure.EnsureDir(runDir); err != nil {
		return "", err
	}
	staging, err := fssecure.MkdirPrivateTemp(runDir, runCheckoutStaging)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(staging)) }()
	if err := materialize(staging); err != nil {
		return "", err
	}
	if err := context.Cause(ctx); err != nil {
		return "", err
	}
	if err := os.Rename(staging, root); err != nil {
		if info, statErr := os.Lstat(root); statErr != nil || !info.IsDir() {
			return "", err
		}
	}
	return root, nil
}

// RunsWithCheckouts lists the runs whose directory holds a checkout or the remains of one.
func RunsWithCheckouts(runs *os.Root) ([]string, error) {
	entries, err := fs.ReadDir(runs.FS(), ".")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		names, err := runCheckoutNames(runs, entry.Name())
		// safety: an unreadable directory is listed too, so its removal fails on its own and stops no other run's.
		if len(names) > 0 || err != nil && !errors.Is(err, fs.ErrNotExist) {
			ids = append(ids, entry.Name())
		}
	}
	return ids, nil
}

func runCheckoutNames(runs *os.Root, run string) ([]string, error) {
	entries, err := fs.ReadDir(runs.FS(), run)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if name := entry.Name(); name == runJobCheckout || name == runPipelineCheckout || name == runInPlaceSource || strings.HasPrefix(name, runCheckoutStaging) {
			names = append(names, name)
		}
	}
	return names, nil
}

// RemoveRunCheckouts deletes a run's checkouts and their remains. A cancelled removal leaves only remains.
func RemoveRunCheckouts(ctx context.Context, runs *os.Root, run string) (err error) {
	root, err := runs.OpenRoot(run)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	names, err := runCheckoutNames(runs, run)
	if err != nil {
		return err
	}
	var failure error
	for _, name := range names {
		if !strings.HasPrefix(name, runCheckoutStaging) {
			// safety: a half-deleted checkout must not keep the name that marks a complete one.
			staged := runCheckoutStaging + name
			err := removeTree(ctx, root, staged)
			if err == nil {
				err = root.Rename(name, staged)
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				failure = cmp.Or(failure, err)
				continue
			}
			name = staged
		}
		failure = cmp.Or(failure, removeTree(ctx, root, name))
	}
	return failure
}

// safety: unlike os.Root.RemoveAll this stops when ctx ends and removes trees with read-only directories, such as a
// Go module cache. It goes on past an entry it cannot remove and returns the first error. An entry that another
// removal takes first counts as removed.
func removeTree(ctx context.Context, parent *os.Root, name string) (err error) {
	defer func() {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	removeErr := parent.Remove(name)
	if removeErr == nil {
		return nil
	}
	info, err := parent.Lstat(name)
	if err != nil || !info.IsDir() {
		return removeErr
	}
	if info.Mode().Perm()&0o700 != 0o700 {
		if err := parent.Chmod(name, 0o700); err != nil {
			return err
		}
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	entries, failure := fs.ReadDir(dir.FS(), ".")
	for _, entry := range entries {
		failure = cmp.Or(failure, removeTree(ctx, dir, entry.Name()))
		if ctx.Err() != nil {
			break
		}
	}
	if failure = cmp.Or(dir.Close(), failure); failure != nil {
		return failure
	}
	return parent.Remove(name)
}
