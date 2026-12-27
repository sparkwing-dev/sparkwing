package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func refuseEmptiedSQLite(path string) error {
	// safety: the markers are read first, so a first start that commits between the two checks is not refused.
	held, err := heldSQLiteStore(path)
	if err != nil || !held {
		return err
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect sqlite database %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		return nil
	}
	return fmt.Errorf("sparkwing: store %s is empty (0 bytes), but this home has held a store before; to restore the backup taken before the last schema upgrade, if there is one, %s; runs recorded since that backup are lost; to restore a backup of your own, follow `sparkwing docs read --topic backup-restore`; or to start fresh without its runs and secrets, %s and start again",
		path, restoreSQLiteBackup(path, "*"), moveSQLiteAside(path))
}

// safety: controllers create these entries only after the store's baseline
// commits, so a first start that was interrupted earlier leaves none of them.
func heldSQLiteStore(path string) (bool, error) {
	for _, name := range []string{"data", "deployment.json"} {
		_, err := os.Lstat(filepath.Join(filepath.Dir(path), name))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("inspect the home of sqlite database %s: %w", path, err)
		}
	}
	return false, nil
}

func isCorruptErr(err error) bool {
	var failure *sqlite.Error
	return errors.As(err, &failure) && failure.Code()&0xff == sqlite3.SQLITE_CORRUPT
}
