package source

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

const runCheckoutCommitFile = "accepted-commit"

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
	name := "committed-source"
	if pipeline {
		name = "pipeline-source"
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
	staging, err := fssecure.MkdirPrivateTemp(runDir, "revision-")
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
