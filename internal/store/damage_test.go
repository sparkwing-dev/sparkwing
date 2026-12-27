package store_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func TestOIDCAuditCheckReportsAuditCorruptionAsCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path, oidcAuditPolicies(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	overwriteAuditPages(t, path)
	st, err = store.Open(path, oidcAuditPolicies(t))
	if err == nil {
		t.Fatal(errors.Join(errors.New("opened a store with corrupt audit pages"), st.Close()))
	}
	var failure *sqlite.Error
	if !errors.As(err, &failure) || failure.Code()&0xff != sqlite3.SQLITE_CORRUPT {
		t.Fatalf("open = %v, want the SQLite corruption error", err)
	}
}

func TestOpenRefusesAnEmptyStoreOnlyBesideControllerState(t *testing.T) {
	for _, tc := range []struct {
		beside  string
		refused bool
	}{
		{beside: "data", refused: true},
		{beside: "deployment.json", refused: true},
		{beside: "credential-epoch"},
	} {
		t.Run(tc.beside, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "state.db")
			for _, name := range []string{path, filepath.Join(home, tc.beside)} {
				if err := os.WriteFile(name, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			st, err := store.Open(path)
			if st != nil {
				if err := st.Close(); err != nil {
					t.Error(err)
				}
			}
			if refused := refusedAsEmptied(err, path); refused != tc.refused || !tc.refused && err != nil {
				t.Fatalf("open = %v, want refused %v", err, tc.refused)
			}
		})
	}
}

const probeKey = "damage-probe"

// safety: the "newer" value lives only in the WAL, as after a kill, and the backup and the main file hold "older".
// The table created and dropped puts the schema page in the WAL, so replaying it onto another file breaks that file.
func crashedStore(t *testing.T, path string) {
	t.Helper()
	live := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(live)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO settings(key,value) VALUES (?,?)`, []any{probeKey, []byte("older")}},
		{`PRAGMA wal_checkpoint(TRUNCATE)`, nil},
		{`VACUUM INTO ?`, []any{path + ".schema-58-20260101T000000Z.bak"}},
		{`UPDATE settings SET value=? WHERE key=?`, []any{[]byte("newer"), probeKey}},
		{`CREATE TABLE damage_probe(value TEXT)`, nil},
		{`DROP TABLE damage_probe`, nil},
	} {
		if _, err := st.DB().Exec(step.query, step.args...); err != nil {
			t.Fatalf("%s: %v", step.query, err)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		copyFile(t, live+suffix, path+suffix)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	body, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func openAndProbe(t *testing.T, path string) (string, error) {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	}()
	var value string
	err = st.DB().QueryRow(`SELECT value FROM settings WHERE key=?`, probeKey).Scan(&value)
	return value, err
}

func TestRestoreStepsRecoverADamagedStoreThatHasALiveWAL(t *testing.T) {
	path := usedHomeWithoutStore(t)
	crashedStore(t, path)
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	_, err := openAndProbe(t, path)
	if !refusedAsEmptied(err, path) {
		t.Fatalf("open = %v, want the emptied store refused", err)
	}
	restore, _, _ := strings.Cut(err.Error(), "to start fresh")
	// safety: a step the message omits must stay undone, or the test repairs what the reader would not.
	steps := regexp.MustCompile(`files aside|\.bak`).FindAllString(restore, -1)
	for _, step := range steps {
		if step == ".bak" {
			backups, err := filepath.Glob(path + ".schema-*.bak")
			if err != nil || len(backups) != 1 {
				t.Fatalf("backups = %v, %v", backups, err)
			}
			copyFile(t, backups[0], path)
			continue
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Rename(path+suffix, path+suffix+".aside"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if value, err := openAndProbe(t, path); err != nil || value != "older" {
		t.Fatalf("after following %q the store holds %q, %v; want the backup's value", restore, value, err)
	}
}

func TestOpenCreatesAStoreBehindADanglingLinkInAUsedHome(t *testing.T) {
	path := usedHomeWithoutStore(t)
	if err := os.Symlink(filepath.Join(t.TempDir(), "target.db"), path); err != nil {
		t.Skip(err)
	}
	if _, err := openAndProbe(t, path); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("open = %v, want a new store without the probe", err)
	}
}

func TestFailedStartAfterAResetIsRefusedUntilMovedAside(t *testing.T) {
	path := usedHomeWithoutStore(t)
	t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", "61")
	if st, err := store.Open(path); err == nil {
		t.Fatal(errors.Join(errors.New("opened with an invalid slice"), st.Close()))
	}
	t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", "")
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("the failed start left %v, %v; want an empty file", info, err)
	}
	_, err := openAndProbe(t, path)
	if !refusedAsEmptied(err, path) {
		t.Fatalf("open = %v, want the emptied store refused", err)
	}
	if _, fresh, _ := strings.Cut(err.Error(), "to start fresh"); !strings.Contains(fresh, "move "+path) || !strings.Contains(fresh, "aside and start again") {
		t.Fatalf("refusal %q does not say to move the file aside", err)
	}
	if err := os.Rename(path, path+".aside"); err != nil {
		t.Fatal(err)
	}
	if _, err := openAndProbe(t, path); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("open after moving the file aside = %v, want a new store", err)
	}
}

func refusedAsEmptied(err error, path string) bool {
	return err != nil && strings.Contains(err.Error(), "store "+path+" is empty (0 bytes)")
}

func usedHomeWithoutStore(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, "state.db")
}

func overwriteAuditPages(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var size int
	if err := db.QueryRow(`PRAGMA page_size`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT rootpage FROM sqlite_master WHERE tbl_name='audit_events' AND rootpage>0`)
	if err != nil {
		t.Fatal(err)
	}
	var pages []int
	for rows.Next() {
		var page int
		if err := rows.Scan(&page); err != nil {
			t.Fatal(err)
		}
		pages = append(pages, page)
	}
	if err := errors.Join(rows.Err(), rows.Close(), db.Close()); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, page := range pages {
		for i := (page - 1) * size; i < page*size; i++ {
			body[i] = 0xff
		}
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}
