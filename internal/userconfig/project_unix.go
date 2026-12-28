//go:build !windows

package userconfig

import (
	"errors"
	"os"
)

// safety: the lock is on the project directory itself, so it needs no lock file in the
// checkout and every process editing it agrees, whatever its HOME.
func acquireProject(root string) (func(), error) {
	dir, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	if err := flockWait(dir); err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	return release(dir), nil
}
