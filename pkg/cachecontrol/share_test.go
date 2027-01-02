package cachecontrol

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSharePreservesPrivateStateAndSurvivesJobCleanup(t *testing.T) {
	source := t.TempDir()
	t.Setenv("SPARKWING_HOME", source)
	home := t.TempDir()
	for _, name := range []string{"config.yaml", "state.db", "secrets.key"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte("private"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := ShareWithHome(home); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "cache", "pipelines", "sentinel"), []byte("cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.yaml", "state.db", "secrets.key"} {
		if body, err := os.ReadFile(filepath.Join(home, name)); err != nil || string(body) != "private" {
			t.Fatalf("private file changed: %s %q %v", name, body, err)
		}
		if _, err := os.Stat(filepath.Join(source, name)); !os.IsNotExist(err) {
			t.Fatalf("private file leaked into shared home: %s %v", name, err)
		}
	}
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(source, "cache", "pipelines", "sentinel")); err != nil || string(body) != "cache" {
		t.Fatalf("job cleanup removed shared cache: %q %v", body, err)
	}
	if err := os.MkdirAll(filepath.Join(home, "cache", "pipelines"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ShareWithHome(home); err == nil {
		t.Fatal("existing private cache was replaced")
	}
}
