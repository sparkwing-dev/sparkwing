package store_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestOIDCAuditCheckReportsAuditCorruptionAsCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(t.Context(), path, oidcAuditPolicies(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	overwriteAuditPages(t, path)
	st, err = store.Open(t.Context(), path, oidcAuditPolicies(t))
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
