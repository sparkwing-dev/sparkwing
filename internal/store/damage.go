package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Controllers create these entries beside state.db after its baseline commits, so Open reads either one as proof
// that the home has held a store. Creating one before the store opens makes an interrupted first start a refusal.
const (
	// DataDirName is the directory of blobs and logs a controller keeps on its own disk.
	DataDirName = "data"
	// DeploymentRecordName is the file naming the store a standalone controller serves.
	DeploymentRecordName = "deployment.json"
)

// ErrStoreEmptied reports a SQLite store without a schema in a home that has held a store.
var ErrStoreEmptied = errors.New("the file holds no schema, but this home has held a store")

type sqliteHomeState struct {
	heldStore bool
	storeFile bool
}

func inspectSQLiteHome(path string) (sqliteHomeState, error) {
	// safety: the home is read before the store, so a first start that commits between the two reads is not refused.
	held, err := heldSQLiteStore(path)
	if err != nil || !held {
		return sqliteHomeState{}, err
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return sqliteHomeState{heldStore: true}, nil
	}
	if err != nil {
		return sqliteHomeState{}, fmt.Errorf("inspect sqlite database %s: %w", path, err)
	}
	// safety: SQLite deletes the WAL of a zero-byte database when it opens it,
	// and that WAL can hold the only copy of the data.
	if info.Mode().IsRegular() && info.Size() == 0 {
		return sqliteHomeState{}, storeEmptiedError(path)
	}
	return sqliteHomeState{heldStore: true, storeFile: info.Mode().IsRegular()}, nil
}

func storeEmptiedError(path string) error {
	backups, err := sqliteSchemaBackups(path)
	if err != nil {
		return fmt.Errorf("sparkwing: refused to open %s: %w; list its schema backups: %w", path, ErrStoreEmptied, err)
	}
	restore := ""
	if len(backups) > 0 {
		restore = "To restore the backup taken before the last schema upgrade, " + copySQLiteBackup(path, "*") + ". Runs recorded after that backup are lost. "
	}
	return fmt.Errorf("sparkwing: refused to open %s: %w. Stop the controller and %s. %sTo restore a backup of your own, follow `sparkwing docs read --topic backup-restore`. To start fresh without the old runs and secrets, start the controller again",
		path, ErrStoreEmptied, moveSQLiteAside(path), restore)
}

func heldSQLiteStore(path string) (bool, error) {
	for _, name := range []string{DataDirName, DeploymentRecordName} {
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
