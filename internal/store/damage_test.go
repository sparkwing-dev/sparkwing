package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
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

func TestOIDCAuditCheckKeepsErrorsThatCannotQuoteAPayload(t *testing.T) {
	st := storetest.New(t).Open(t, oidcAuditPolicies(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := store.CheckOIDCAuditPrivacyForTest(ctx, st); !errors.Is(err, context.Canceled) {
		t.Fatalf("check = %v, want the cancellation it hit", err)
	}
}

func TestOIDCAuditCheckHidesTheParserErrorForAMalformedPayload(t *testing.T) {
	st := storetest.New(t).Open(t, oidcAuditPolicies(t))
	seedHistoricalOIDCAudit(t, st, `{person@example.test`)
	err := store.CheckOIDCAuditPrivacyForTest(t.Context(), st)
	if err == nil || errors.Unwrap(err) != nil || strings.Contains(err.Error(), "person@example.test") {
		t.Fatalf("check = %v, want an error that carries neither the payload nor the parser's error", err)
	}
}

type digesterWithoutRetainedKeys struct{ err error }

func (d digesterWithoutRetainedKeys) OIDCAuditDigest(keyID, _, _ string) (string, string, error) {
	if keyID != "" {
		return "", "", d.err
	}
	digest := strings.Repeat("a", 64)
	return digest, digest, nil
}

func TestOIDCAuditScrubReportsADigestFailureAsItself(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	seedHistoricalOIDCAudit(t, st, historicalOIDCAttrs)
	prepareOIDCSchema39(t, st)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	keyLost := errors.New("retained key is gone")
	st, err := target.TryOpen(store.WithPolicies(func(*store.Store) (store.Policies, error) {
		return store.Policies{AuditDigests: digesterWithoutRetainedKeys{keyLost}}, nil
	}))
	if err == nil {
		t.Fatal(errors.Join(errors.New("opened without scrubbing the history"), st.Close()))
	}
	if !errors.Is(err, keyLost) {
		t.Fatalf("open = %v, want the digest failure", err)
	}
}

func TestOpenRefusesAStoreWithoutASchemaOnlyBesideControllerState(t *testing.T) {
	for _, damage := range []struct {
		name  string
		apply func(*testing.T, string)
	}{
		{"zero bytes", func(t *testing.T, path string) { writeFile(t, path, nil) }},
		{"lost WAL", loseWAL},
	} {
		for _, tc := range []struct {
			beside  string
			refused bool
		}{
			{beside: "data", refused: true},
			{beside: "deployment.json", refused: true},
			{beside: "credential-epoch"},
		} {
			t.Run(damage.name+" beside "+tc.beside, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "state.db")
				damage.apply(t, path)
				writeFile(t, filepath.Join(filepath.Dir(path), tc.beside), nil)
				before := readFile(t, path)
				_, err := openAndProbe(t, path)
				if !tc.refused {
					if !errors.Is(err, sql.ErrNoRows) {
						t.Fatalf("open = %v, want a new store without the probe", err)
					}
					return
				}
				if !errors.Is(err, store.ErrStoreEmptied) || !strings.Contains(err.Error(), path) {
					t.Fatalf("open = %v, want ErrStoreEmptied naming %s", err, path)
				}
				if !bytes.Equal(readFile(t, path), before) {
					t.Fatal("the refusal changed the store file")
				}
			})
		}
	}
}

func TestRefusalKeepsTheWALOfAZeroByteStore(t *testing.T) {
	path := usedHomeWithoutStore(t)
	crashedStore(t, path)
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	wal := readFile(t, path+"-wal")
	if len(wal) == 0 {
		t.Fatal("the crashed store has no WAL")
	}
	if _, err := openAndProbe(t, path); !errors.Is(err, store.ErrStoreEmptied) {
		t.Fatalf("open = %v, want ErrStoreEmptied", err)
	}
	if after, err := os.ReadFile(path + "-wal"); err != nil || !bytes.Equal(after, wal) {
		t.Fatalf("the refusal left %d of %d WAL bytes, %v", len(after), len(wal), err)
	}
}

func TestConcurrentFirstStartsAreNotRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	// safety: one opener creates the store and three overlap it; more only slow the test.
	const starts = 4
	errs := make(chan error, starts)
	for range starts {
		go func() {
			st, err := store.Open(path)
			if err != nil {
				errs <- err
				return
			}
			errs <- errors.Join(os.MkdirAll(filepath.Join(filepath.Dir(path), "data"), 0o700), st.Close())
		}()
	}
	for range starts {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestOpenWarnsWhenItCreatesAStoreInAUsedHome(t *testing.T) {
	used := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Mkdir(filepath.Join(filepath.Dir(path), "data"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, string)
		warns   int
	}{
		{name: "first start", prepare: func(*testing.T, string) {}},
		{name: "interrupted first start", prepare: func(t *testing.T, path string) { writeFile(t, path, nil) }},
		{name: "missing store in a used home", prepare: used, warns: 1},
		{name: "dangling link in a used home", warns: 1, prepare: func(t *testing.T, path string) {
			used(t, path)
			if err := os.Symlink(filepath.Join(t.TempDir(), "target.db"), path); err != nil {
				t.Skip(err)
			}
		}},
		{name: "restart", prepare: func(t *testing.T, path string) {
			used(t, path)
			crashedStore(t, path)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			tc.prepare(t, path)
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(previous) })
			if _, err := openAndProbe(t, path); err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			if got := strings.Count(logs.String(), "level=WARN"); got != tc.warns || tc.warns > 0 && !strings.Contains(logs.String(), path) {
				t.Fatalf("open logged %q, want %d warnings naming %s", logs.String(), tc.warns, path)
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

// safety: before SQLite's first checkpoint only the WAL holds the schema, so copying the main file alone loses it.
func loseWAL(t *testing.T, path string) {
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
	copyFile(t, live, path)
	if len(readFile(t, path)) == 0 {
		t.Fatal("the live store has a zero-byte main file, want SQLite's header page")
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func writeFile(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	writeFile(t, to, readFile(t, from))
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

var printedStep = regexp.MustCompile(`(?i)\bmove (.+?) files aside|\bcopy the newest (\S+) to (\S+?)[.;,]? `)

// safety: a step or file the message omits must stay undone, or the test repairs what the reader would not.
func followPrintedSteps(t *testing.T, message, path string) {
	t.Helper()
	for _, step := range printedStep.FindAllStringSubmatch(message, -1) {
		if step[2] != "" {
			backups, err := filepath.Glob(step[2])
			if err != nil || len(backups) != 1 {
				t.Fatalf("backups = %v, %v", backups, err)
			}
			copyFile(t, backups[0], step[3])
			continue
		}
		for _, name := range strings.Fields(step[1]) {
			if !strings.HasPrefix(name, path) {
				continue
			}
			err := os.Rename(name, name+".aside")
			if err != nil && (name == path || !errors.Is(err, os.ErrNotExist)) {
				t.Fatal(err)
			}
		}
	}
}

func TestRestoreStepsRecoverADamagedStoreThatHasALiveWAL(t *testing.T) {
	path := usedHomeWithoutStore(t)
	crashedStore(t, path)
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	_, err := openAndProbe(t, path)
	if !errors.Is(err, store.ErrStoreEmptied) {
		t.Fatalf("open = %v, want ErrStoreEmptied", err)
	}
	refusal := err.Error()
	followPrintedSteps(t, refusal, path)
	if value, err := openAndProbe(t, path); err != nil || value != "older" {
		t.Fatalf("after following %q the store holds %q, %v; want the backup's value", refusal, value, err)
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
	if !errors.Is(err, store.ErrStoreEmptied) {
		t.Fatalf("open = %v, want ErrStoreEmptied", err)
	}
	if strings.Contains(err.Error(), ".bak") {
		t.Fatalf("refusal %q offers a schema backup that does not exist", err)
	}
	followPrintedSteps(t, err.Error(), path)
	if _, err := openAndProbe(t, path); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("open after moving the file aside = %v, want a new store", err)
	}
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
