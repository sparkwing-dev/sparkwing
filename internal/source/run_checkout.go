package source

import (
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
	data, err := os.ReadFile(filepath.Join(root, runCheckoutCommitFile))
	if err != nil {
		return "", fmt.Errorf("read run checkout commit: %w", err)
	}
	commit := string(data)
	if !runspec.IsCommitID(commit) {
		return "", errors.New("invalid run checkout commit")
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
		if name := entry.Name(); name == runJobCheckout || name == runPipelineCheckout || strings.HasPrefix(name, runCheckoutStaging) {
			names = append(names, name)
		}
	}
	return names, nil
}

// RemoveRunCheckouts deletes a run's checkouts and their remains, and returns the size of the files it deleted.
func RemoveRunCheckouts(runs *os.Root, run string) (size int64, err error) {
	root, err := runs.OpenRoot(run)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	names, err := runCheckoutNames(runs, run)
	if err != nil {
		return 0, err
	}
	for _, name := range names {
		removing := name
		if !strings.HasPrefix(name, runCheckoutStaging) {
			// safety: a half-deleted checkout must not keep the name that marks a complete one.
			removing = runCheckoutStaging + name
			if err := errors.Join(root.RemoveAll(removing), root.Rename(name, removing)); err != nil {
				return size, err
			}
		}
		bytes, err := treeSize(root, removing)
		if err := errors.Join(err, root.RemoveAll(removing)); err != nil {
			return size, err
		}
		size += bytes
	}
	return size, nil
}

func treeSize(root *os.Root, name string) (size int64, err error) {
	err = fs.WalkDir(root.FS(), name, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		info, err := entry.Info()
		if err == nil {
			size += info.Size()
		}
		return err
	})
	return size, err
}
