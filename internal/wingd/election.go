package wingd

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
)

func (d *Daemon) elect() (bool, error) {
	f, err := acquireProcessLock(d.layout)
	d.lockFile = f
	return f != nil, err
}

// AcquireControllerLock excludes other controllers and wingd for this home.
// Close the returned file only after the controller has stopped using its store.
func AcquireControllerLock(home string) (*processLock, error) {
	return acquireAuthorizedControllerLock(home, managedController)
}

// AcquireRestoreLock excludes serving and other restore operations until restore completes.
func AcquireRestoreLock(home string) (*processLock, error) {
	return acquireAuthorizedControllerLock(home, managedRestore)
}

func acquireAuthorizedControllerLock(home string, role managedBuildRole) (*processLock, error) {
	l, err := resolveLayout(home)
	if err != nil {
		return nil, err
	}
	lock, err := acquireProcessLock(l)
	if err != nil {
		return nil, err
	}
	if lock == nil {
		return nil, fmt.Errorf("another controller or wingd already owns store directory %s", home)
	}
	if err := lock.authorizeExecutable(role); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}

type processLock struct {
	authority *os.File
	legacy    *os.File
}

func (l *processLock) Close() error {
	if l.authority == nil {
		return l.legacy.Close()
	}
	return errors.Join(l.authority.Close(), l.legacy.Close())
}

func (l layout) ownershipLock() (string, error) {
	home, err := filepath.EvalSymlinks(l.home)
	if errors.Is(err, os.ErrNotExist) {
		parent, resolveErr := filepath.EvalSymlinks(filepath.Dir(l.home))
		if errors.Is(resolveErr, os.ErrNotExist) {
			return "", nil
		}
		if resolveErr != nil {
			return "", resolveErr
		}
		home, err = filepath.Join(parent, filepath.Base(l.home)), nil
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(home), "."+filepath.Base(home)+".sparkwing-owner.lock"), nil
}

func acquireProcessLock(l layout) (*processLock, error) {
	if err := l.ensureDir(); err != nil {
		return nil, err
	}
	return acquireHomeLock(l, l.lock)
}

func managedStartLock(ownership string) string {
	return strings.TrimSuffix(ownership, ".lock") + ".start.lock"
}

func acquireHomeLock(l layout, legacyPath string) (*processLock, error) {
	legacy, err := tryProcessLock(legacyPath)
	if err != nil || legacy == nil {
		return nil, err
	}
	lock := &processLock{legacy: legacy}
	path, err := l.ownershipLock()
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	managed, err := hasManagedOwnership(path)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	if !managed {
		return lock, nil
	}
	if legacyPath == l.start {
		path = managedStartLock(path)
	}
	lock.authority, err = tryProcessLock(path)
	if err != nil || lock.authority == nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}

func hasManagedOwnership(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	for _, file := range []string{path, managedBuildRecord(path)} {
		if _, err := os.Lstat(file); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

func tryProcessLock(path string) (*os.File, error) {
	f, err := fssecure.OpenFile(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, fmt.Errorf("wingd: open lock %s: %w", path, err)
	}
	ok, err := flockTry(f)
	if err != nil || !ok {
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("wingd: flock %s: %w", path, err)
		}
		return nil, nil
	}
	return f, nil
}

func (d *Daemon) releaseLock() {
	if d.lockFile == nil {
		return
	}
	_ = d.lockFile.Close()
	d.lockFile = nil
}

func LockHeld(home string) (bool, error) {
	l, err := resolveLayout(home)
	if err != nil {
		return false, err
	}
	return processLockHeld(l)
}

func processLockHeld(l layout) (bool, error) {
	path, err := l.ownershipLock()
	if err != nil || path == "" {
		return false, err
	}
	if held, err := flockHeld(path); err != nil || held {
		return held, err
	}
	return flockHeld(l.lock)
}

// StartPending reports whether a controller for home is on its way without
// starting one: another process holds the start claim, or a controller still
// holds the election lock while its API socket is not answering.
func StartPending(home string) (bool, error) {
	l, err := resolveLayout(home)
	if err != nil {
		return false, err
	}
	if held, err := flockHeld(l.start); err != nil || held {
		return held, err
	}
	path, err := l.ownershipLock()
	if err != nil {
		return false, err
	}
	if path != "" {
		if held, err := flockHeld(managedStartLock(path)); err != nil || held {
			return held, err
		}
	}
	return processLockHeld(l)
}

func flockHeld(path string) (bool, error) {
	f, err := fssecure.OpenFile(path, os.O_RDWR)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("wingd: open lock %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	ok, err := flockTry(f)
	if err != nil {
		return false, fmt.Errorf("wingd: flock %s: %w", path, err)
	}
	if !ok {
		return true, nil
	}
	_ = flockUnlock(f)
	return false, nil
}

const maxSocketRotations = 3

func (d *Daemon) bindListener() (net.Listener, error) {
	for rotation := 0; ; rotation++ {
		ln, err := d.bind(d.layout.sock)
		if !errors.Is(err, errUnsafeSocketDir) || rotation == maxSocketRotations {
			return ln, err
		}
		if rerr := rotateSocketToken(d.layout.dir); rerr != nil {
			return nil, errors.Join(err, rerr)
		}
		moved, rerr := daemonLayout(d.layout.home)
		if rerr != nil {
			return nil, errors.Join(err, rerr)
		}
		d.cfg.logf("socket directory %s is unsafe; moving to %s", filepath.Dir(d.layout.sock), filepath.Dir(moved.sock))
		d.layout.sock, d.layout.apiSock = moved.sock, moved.apiSock
	}
}

func (d *Daemon) bind(path string) (net.Listener, error) {
	if d.listen != nil {
		return d.listen(path)
	}
	return bindSocket(path)
}

type SocketPreparation uint8

const (
	socketPreparationUnknown SocketPreparation = iota
	SocketPreparationElectionHeld
	SocketPreparationReady
	SocketPreparationCleanupFailed
)

// ClaimDaemonStart serializes startup until the socket answers. The daemon
// acquires its own election lock after spawning, leaving a gap for duplicate starters.
func ClaimDaemonStart(home string) (release func(), claimed bool, err error) {
	l, err := daemonLayout(home)
	if err != nil {
		return nil, false, err
	}
	if err := l.ensureDir(); err != nil {
		return nil, false, err
	}
	lock, err := acquireHomeLock(l, l.start)
	if err != nil || lock == nil {
		return nil, false, err
	}
	return func() {
		_ = lock.Close() //nolint:errcheck // The start claim release callback cannot return an error.
	}, true, nil
}

func PrepareDaemonSocket(home string) (_ SocketPreparation, result error) {
	l, err := daemonLayout(home)
	if err != nil {
		return socketPreparationUnknown, err
	}
	lock, err := acquireProcessLock(l)
	if err != nil {
		return socketPreparationUnknown, err
	}
	if lock == nil {
		return SocketPreparationElectionHeld, nil
	}
	defer func() { result = errors.Join(result, lock.Close()) }()
	// safety: holding the election lock proves no daemon serves this home, so a
	// socket left at the path is stale and must not divert clients.
	if err := os.Remove(l.sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return SocketPreparationCleanupFailed, err
	}
	return SocketPreparationReady, nil
}
