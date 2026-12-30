package source

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
)

const runInPlaceSource = "in-place-source"

// UncommittedChanges reports whether a checkout holds staged, unstaged or untracked changes, ignored files aside.
// It is the one definition for both the fact a run records and the source a retry reads. The environment must select
// the user's own Git configuration: a file ignored only there is not a change. Edits hidden with skip-worktree, which
// sparse checkouts set, or assume-unchanged are not seen.
func UncommittedChanges(ctx context.Context, environment []string, checkout string) (bool, error) {
	// safety: without optional locks, reading status cannot block a git command running in the same checkout.
	cmd := procenv.ControlCommandContext(ctx, append([]string{}, environment...), "git", "-c", "core.longpaths=true", "--no-optional-locks", "-C", checkout, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	out, err := cmd.Output()
	if gitExit(err, 128) {
		// safety: an unreadable checkout counts as changed; source acquisition reports a missing repository.
		return true, nil
	}
	return len(out) > 0, err
}

// safety: a retry runs the recorded commit, so it reads the checkout in place only while the checkout holds exactly
// that commit. The accepted run decides once: a file one job writes must not move the next job to another source.
func (o Options) retrySource(ctx context.Context, client *gitClient, environment []string, spec Spec) (retry, commit bool, err error) {
	if o.Lineage.RetryOf == "" && o.Lineage.ParentRunID == "" {
		return false, false, nil
	}
	if o.Run != "" {
		if decided, commit, err := o.decidedSource(o.Run); err != nil || decided {
			return decided, commit, err
		}
	}
	if o.Lineage.RetryOf == "" {
		// safety: a child at its parent's revision reads what a retried parent reads.
		decided, parent, err := o.decidedSource(o.Lineage.ParentRunID)
		if err != nil || !decided {
			return false, false, err
		}
		commit = parent
	} else {
		head, headErr := client.run(ctx, spec.LocalCheckout, "", "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
		commit = headErr != nil || !strings.EqualFold(head, spec.SHA)
		if !commit {
			if commit, err = UncommittedChanges(ctx, environment, spec.LocalCheckout); err != nil {
				return false, false, err
			}
		}
	}
	if o.Run == "" || commit {
		return true, commit, nil
	}
	run := filepath.Join(o.RunRoot, o.Run)
	if err := errors.Join(fssecure.EnsureDir(o.RunRoot), fssecure.EnsureDir(run)); err != nil {
		return false, false, err
	}
	return true, false, os.WriteFile(filepath.Join(run, runInPlaceSource), nil, 0o600)
}

func (o Options) decidedSource(run string) (decided, commit bool, err error) {
	root, err := runCheckoutPath(o.RunRoot, run, false)
	if err != nil {
		return false, false, err
	}
	if commit, err = publishedRunCheckout(root); err != nil || commit {
		return commit, commit, err
	}
	_, err = os.Lstat(filepath.Join(filepath.Dir(root), runInPlaceSource))
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	return err == nil, false, err
}
