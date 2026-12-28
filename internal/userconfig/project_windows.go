//go:build windows

package userconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
)

// safety: Windows cannot lock a directory handle, so each project gets a lock file in the
// user config directory; processes with different user profiles do not exclude each other.
func acquireProject(root string) (func(), error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return nil, err
	}
	dir, err := fssecure.ConfigDir()
	if err != nil {
		return nil, err
	}
	if err := fssecure.EnsureConfigDir(dir); err != nil {
		return nil, err
	}
	key := sha256.Sum256([]byte(strings.ToLower(resolved)))
	return lock(filepath.Join(dir, "project-"+hex.EncodeToString(key[:])))
}
