package store

import (
	"errors"
	"fmt"
)

var errPendingOIDCScrub = errors.New("sparkwing: this store holds OIDC audit rows with raw audience and subject text, so it was left unchanged; start the Sparkwing v0.99.0 controller on it once with the usual secrets key, which replaces that text with digests, then start this binary")

// path is the SQLite file, or empty for PostgreSQL.
func schemaMismatchError(version int, path string) error {
	if version > expectedSchemaVersion {
		if path != "" {
			return fmt.Errorf("sparkwing: upgrade the installed CLI (`sparkwing update`); store schema version %d is newer than this binary (expects %d); backup restore loses newer runs: to restore a backup matching this binary, %s; runs recorded since that backup are lost",
				version, expectedSchemaVersion, restoreSQLiteBackup(path, fmt.Sprintf("%d-*", expectedSchemaVersion)))
		}
		return fmt.Errorf("sparkwing: upgrade the installed CLI (`sparkwing update`); store schema version %d is newer than this binary (expects %d); backup restore loses newer runs: restore a backup matching this binary into a separate database", version, expectedSchemaVersion)
	}
	if step, ok := schemaUpgradeFrom(version); ok {
		return fmt.Errorf("sparkwing: store schema version %d is older than this binary (expects %d); start the controller with this binary once to upgrade the %s store in place, then run this again", version, expectedSchemaVersion, step.release)
	}
	return fmt.Errorf("sparkwing: store schema version %d is older than this binary (expects %d); open it once with Sparkwing v0.99.0, which upgrades schema 30 and later, then start this binary; or %s", version, expectedSchemaVersion, schemaRecreateRemedy(path))
}

// safety: an upgrade changes only the exact released baseline it names; any other
// store at that version is refused unchanged.
func schemaUpgradeDigestError(step schemaUpgrade, recorded, path string) error {
	return fmt.Errorf("sparkwing: store schema version %d baseline digest %q is not the %s baseline %q this binary upgrades, so it left the store unchanged; open it once with Sparkwing %s to record its digest, then start this binary; or %s",
		step.from, recorded, step.release, step.digest, step.release, schemaRecreateRemedy(path))
}

func moveSQLiteAside(path string) string {
	return "move " + path + " and any " + path + "-wal and " + path + "-shm files aside"
}

func copySQLiteBackup(path, schema string) string {
	return "copy the newest " + path + ".schema-" + schema + ".bak to " + path
}

func restoreSQLiteBackup(path, schema string) string {
	return "stop the controller, " + moveSQLiteAside(path) + ", and " + copySQLiteBackup(path, schema)
}

func schemaRecreateRemedy(path string) string {
	remedy := "point the server at an empty database"
	if path != "" {
		remedy = moveSQLiteAside(path)
	}
	return fmt.Sprintf("back up the store and use a binary matching it; this build cannot upgrade it; preserve secrets, configured identities and automation before any reset, and review billing records separately; to start fresh, %s and start again", remedy)
}

func schemaBaselineMismatchError(recorded, expected, path string) error {
	return fmt.Errorf("sparkwing: store schema version %d baseline digest %q differs from this binary's %q; %s", expectedSchemaVersion, recorded, expected, schemaRecreateRemedy(path))
}
