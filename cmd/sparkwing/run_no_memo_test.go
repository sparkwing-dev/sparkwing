package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
)

func TestRunWarnsOnceThatNoMemoHasNoEffect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("SPARKWING_HOME", home)
	t.Setenv("SPARKWING_CONFIG", filepath.Join(home, "config.yaml"))
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(home, "secrets.key"))
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(cloud.Close)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("profiles:\n  offline:\n    controller: {url: "+cloud.URL+", token: swu_test}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := initSnapshotRepo(t)
	writeSDKFixture(t, filepath.Join(repo, ".sparkwing"), "package main\n\nfunc main() {}\n")
	runSnapshotGit(t, repo, "add", ".")
	runSnapshotGit(t, repo, "commit", "-qm", "pipeline fixture")
	t.Chdir(repo)
	inv, err := clisurface.Parse("sparkwing", []string{"run", "hello", "--route", "cloud", "--profile", "offline", "--no-memo"})
	if err != nil {
		t.Fatal(err)
	}
	stderr := captureStderr(t, func() {
		err = dispatchRunWithEngine(inv, func(string, func() error) error { return nil })
	})
	if err == nil {
		t.Fatal("a controller that refuses the caller ran the pipeline")
	}
	const warning = "warning: --no-memo has no effect: result reuse is not available, so every job runs\n"
	if strings.Count(stderr, warning) != 1 {
		t.Fatalf("stderr = %q, run error %v", stderr, err)
	}
}
