package userconfig

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// safety: an edit takes milliseconds, so a wait this long means another command is busy and the user should know.
const lockNotice = time.Second

var unlockableWarned sync.Map

// safety: a filesystem without flock must not stop an edit, so a lock failure is
// reported once per project and the edit goes on unlocked.
func unlocked(root string, err error) (release func()) {
	if _, warned := unlockableWarned.LoadOrStore(root, true); !warned {
		fmt.Fprintf(os.Stderr, "sparkwing: cannot lock %s, so do not edit this project from two commands at once: %v\n", root, err)
	}
	return func() {}
}

// LockedProject is a project this process may edit. Functions that edit a
// project's shared files take one, so a caller has to lock first.
type LockedProject struct {
	dir    string
	unlock func()
}

// Dir is the locked project's .sparkwing directory. It panics on a value that
// did not come from LockProject.
func (p *LockedProject) Dir() string {
	if p.unlock == nil {
		panic("userconfig: LockedProject used without LockProject") //nolint:forbidigo // safety: an empty dir would edit the files of the current directory.
	}
	return p.dir
}

// Unlock lets the next caller of LockProject edit the project.
func (p *LockedProject) Unlock() { p.unlock() }

// LockProject waits until no other caller of LockProject holds the project
// whose .sparkwing directory is dir, and holds it until Unlock runs. A second
// call for the same project before that waits forever. dir need not exist, but
// its parent must. Where the platform or filesystem cannot provide the lock it
// warns on stderr and returns anyway. The only error is ctx ending first.
func LockProject(ctx context.Context, dir string) (*LockedProject, error) {
	root := filepath.Dir(dir)
	unlock, err := waitToEdit(ctx, root, func() (func(), error) { return acquireProject(root) })
	if err != nil {
		if errors.Is(err, ctx.Err()) {
			return nil, err
		}
		unlock = unlocked(root, err)
	}
	return &LockedProject{dir, unlock}, nil
}

func waitToEdit(ctx context.Context, name string, acquire func() (func(), error)) (func(), error) {
	type result struct {
		unlock func()
		err    error
	}
	acquired := make(chan result, 1)
	go func() {
		unlock, err := acquire()
		acquired <- result{unlock, err}
	}()
	notice := time.After(lockNotice)
	for {
		select {
		case got := <-acquired:
			return got.unlock, got.err
		case <-notice:
			fmt.Fprintf(os.Stderr, "sparkwing: waiting for another command to finish editing %s; press Ctrl-C to stop waiting\n", name)
		case <-ctx.Done():
			go func() {
				if got := <-acquired; got.err == nil {
					got.unlock()
				}
			}()
			return nil, fmt.Errorf("wait to edit %s: %w", name, ctx.Err())
		}
	}
}

// EditUnderFileLock replaces an existing file's content with what edit makes of
// it, holding an exclusive lock on the file from before the read until after the
// write. The go command guards go.mod and go.sum the same way, so neither loses
// the other's edit or reads half of it. The file is overwritten in place because
// that lock belongs to the file, not to its name. An error from edit or from a
// write, or ctx ending before the lock is free, leaves the old content; a process
// killed during the write can still leave the file torn.
func EditUnderFileLock(ctx context.Context, path string, edit func([]byte) ([]byte, error)) (err error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	var closeErr error
	unlock, err := waitToEdit(ctx, path, func() (func(), error) {
		if err := flockWait(f); err != nil {
			return nil, errors.Join(fmt.Errorf("lock %s: %w", path, err), f.Close())
		}
		return func() { closeErr = errors.Join(flockUnlock(f), f.Close()) }, nil
	})
	if err != nil {
		return err
	}
	defer func() {
		unlock()
		err = errors.Join(err, closeErr)
	}()
	before, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	after, err := edit(before)
	if err != nil {
		return err
	}
	return overwrite(f, before, after)
}

// safety: a longer tail goes first and the file shrinks last, so a full disk fails
// before any old byte is overwritten; cmd/go's lockedfile.Transform uses this order.
func overwrite(f *os.File, before, after []byte) error {
	kept := min(len(before), len(after))
	_, err := f.WriteAt(after[kept:], int64(kept))
	if err == nil {
		_, err = f.WriteAt(after[:kept], 0)
	}
	if err == nil {
		err = f.Truncate(int64(len(after)))
	}
	if err == nil {
		return nil
	}
	_, undo := f.WriteAt(before, 0)
	if undo = errors.Join(undo, f.Truncate(int64(len(before)))); undo != nil {
		undo = fmt.Errorf("put back the old content of %s, which may now be damaged: %w", f.Name(), undo)
	}
	return errors.Join(err, undo)
}
