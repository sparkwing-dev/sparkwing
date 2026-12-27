package fssecure

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ReplaceFile puts body at path through a temporary file and a rename, so a
// reader sees the old content or the new and an interrupted write leaves the
// old. A process that holds a lock on the old file, as go does on go.mod and
// go.sum, would go on editing a file that is gone, so edit those in place.
func ReplaceFile(path string, body []byte, mode os.FileMode) (result error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".write-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.Remove(file.Name()); err != nil && !os.IsNotExist(err) && result == nil {
			result = err
		}
	}()
	if err := file.Chmod(mode); err != nil {
		return errors.Join(fmt.Errorf("set staged mode: %w", err), file.Close())
	}
	if _, err := file.Write(body); err != nil {
		return errors.Join(fmt.Errorf("write staged file: %w", err), file.Close())
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// ReplaceContent is ReplaceFile for a file the user owns: it keeps the file's
// mode and writes behind a symlink. A file that does not exist is created
// readable by everyone, as a checkout's files are.
func ReplaceContent(path string, body []byte) error {
	mode := os.FileMode(0o644)
	target, err := filepath.EvalSymlinks(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ReplaceFile(path, body, mode)
	case err != nil:
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	return ReplaceFile(target, body, info.Mode().Perm())
}
