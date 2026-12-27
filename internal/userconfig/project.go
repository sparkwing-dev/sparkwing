package userconfig

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// safety: an edit takes milliseconds, so a wait this long means another command is busy and the user should know.
const projectLockNotice = time.Second

var unlockableWarned sync.Map

// safety: the edit worked without a lock before there was one, so a lock failure is
// reported, once per project, and the edit goes on unlocked.
func unlocked(root string, err error) (release func()) {
	if _, warned := unlockableWarned.LoadOrStore(root, true); !warned {
		fmt.Fprintf(os.Stderr, "sparkwing: cannot lock %s, so do not edit this project from two commands at once: %v\n", root, err)
	}
	return func() {}
}

// LockProject excludes every other sparkwing process that edits the project
// files under root, the directory holding .sparkwing, until the returned
// function runs. Where the platform or filesystem cannot provide the lock it
// warns on stderr and returns anyway. The only error is ctx ending first.
func LockProject(ctx context.Context, root string) (func(), error) {
	type result struct {
		unlock func()
		err    error
	}
	acquired := make(chan result, 1)
	go func() {
		unlock, err := acquireProject(root)
		acquired <- result{unlock, err}
	}()
	notice := time.After(projectLockNotice)
	for {
		select {
		case got := <-acquired:
			if err := got.err; err != nil {
				return unlocked(root, err), nil
			}
			return got.unlock, nil
		case <-notice:
			fmt.Fprintf(os.Stderr, "sparkwing: waiting for another sparkwing command to finish editing %s; press Ctrl-C to stop waiting\n", root)
		case <-ctx.Done():
			go func() {
				if got := <-acquired; got.err == nil {
					got.unlock()
				}
			}()
			return nil, fmt.Errorf("wait to edit %s: %w", root, ctx.Err())
		}
	}
}

// RewriteUnderFileLock replaces an existing file's content in place under an
// exclusive lock on the file itself, which is how the go command guards go.mod:
// go waits for the whole content instead of reading it part way through.
func RewriteUnderFileLock(path string, body []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := flockWait(f); err != nil {
		return errors.Join(err, f.Close())
	}
	err = f.Truncate(0)
	if err == nil {
		_, err = f.Write(body)
	}
	return errors.Join(err, flockUnlock(f), f.Close())
}
