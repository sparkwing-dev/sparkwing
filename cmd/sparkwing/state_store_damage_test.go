package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

func damageHome(t *testing.T) string {
	t.Helper()
	testhome.Set(t, testhome.TempDir(t))
	t.Setenv("XDG_CONFIG_HOME", testhome.TempDir(t))
	t.Setenv("SPARKWING_CONFIG", filepath.Join(testhome.TempDir(t), "missing.yaml"))
	home := testhome.TempDir(t)
	t.Setenv("SPARKWING_HOME", home)
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(home, "secrets.key"))
	return home
}

func startAndCloseController(t *testing.T, home string) error {
	t.Helper()
	owner, err := openLocalController(t.Context(), home)
	if err != nil {
		return err
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	return nil
}

func emptyStore(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLocalControllerRefusesToReplaceAnEmptiedStore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		used    bool
		prepare func(*testing.T, string)
		refused bool
	}{
		{name: "empty file in a used home", used: true, prepare: emptyStore, refused: true},
		{name: "store moved aside in a used home", used: true, prepare: func(t *testing.T, path string) {
			t.Helper()
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "empty file left by an interrupted first start", prepare: emptyStore},
		{name: "fresh home", prepare: func(*testing.T, string) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := damageHome(t)
			path := filepath.Join(home, "state.db")
			if tc.used {
				if err := startAndCloseController(t, home); err != nil {
					t.Fatal(err)
				}
			}
			tc.prepare(t, path)
			err := startAndCloseController(t, home)
			info, statErr := os.Stat(path)
			if statErr != nil {
				t.Fatal(statErr)
			}
			if !tc.refused {
				if err != nil || info.Size() == 0 {
					t.Fatalf("start = %v with a %d byte store, want a new store", err, info.Size())
				}
				return
			}
			if err == nil || info.Size() != 0 {
				t.Fatalf("start = %v and left a %d byte store, want a refusal that leaves the empty file", err, info.Size())
			}
			for _, want := range []string{path, "0 bytes", "backup-restore", "aside"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not mention %q", err, want)
				}
			}
		})
	}
}
