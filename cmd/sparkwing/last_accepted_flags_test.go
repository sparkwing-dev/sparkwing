//go:build unix

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func serveAcceptedRuns(t *testing.T, home string, runs []controllerwire.RunDetail) {
	t.Helper()
	serveRunList(t, home, func(w http.ResponseWriter, r *http.Request) {
		if limit := r.URL.Query().Get("limit"); limit != "5" {
			t.Errorf("help read %s runs, want 5", limit)
		}
		if err := json.NewEncoder(w).Encode(controllerwire.RunPage{Runs: runs}); err != nil {
			t.Error(err)
		}
	})
}

func serveRunList(t *testing.T, home string, list http.HandlerFunc) {
	t.Helper()
	socket, err := wingd.EnsureSocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(socket)) })
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/runs") {
			list(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(wingd.LocalStatus{Running: true, PID: 1, Version: "v1.0.0"}); err != nil {
			t.Error(err)
		}
	}))
	if err := server.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
}

func shortHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("SPARKWING_HOME", home)
	return home
}

func flagProject(t *testing.T) string {
	t.Helper()
	projectAt(t, "pipelines:\n  - name: demo\n    entrypoint: Demo\n    description: does the demo\n")
	dir, err := findSparkwingDir()
	if err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, filepath.Join(dir, "go.mod"), "module flagfixture\n\ngo 1.26\n")
	return dir
}

func helpText(t *testing.T, dir string) string {
	t.Helper()
	return captureStdout(t, func() {
		if err := runSelectedHelp(dir, "demo", runFlags{}); err != nil {
			t.Fatal(err)
		}
	})
}

func acceptedRun(number int64, repo string, sealed *time.Time, flags ...string) controllerwire.RunDetail {
	var detail controllerwire.RunDetail
	detail.Number, detail.SealedAt = number, sealed
	detail.Inputs.Git.Repository.Display = repo
	for _, flag := range flags {
		detail.ArgumentDeclarations = append(detail.ArgumentDeclarations, nodewire.ArgumentDescription{Name: flag, Type: "string", Description: "the " + flag})
	}
	return detail
}

func TestPipelineHelpFlagsSectionIsOneOfFourTexts(t *testing.T) {
	flag := nodewire.ArgumentDescription{Name: "target", Type: "string"}
	for label, tt := range map[string]struct {
		found   *acceptedFlags
		problem string
		want    string
	}{
		"flags": {
			found: &acceptedFlags{Flags: []nodewire.ArgumentDescription{flag}, Run: 7, Repository: "acme/repo"},
			want:  "PIPELINE FLAGS (after --), as of run #7 in acme/repo; the source may have changed since\n" + pipelineFlagLine(flag) + "\n\n",
		},
		"no flags": {
			found: &acceptedFlags{Run: 7, Repository: "acme/repo"},
			want:  "No pipeline-specific flags as of run #7 in acme/repo; the source may have changed since.\n\n",
		},
		"none accepted": {want: "PIPELINE FLAGS\n  Not known yet: the newest 5 runs of this pipeline on the local controller include no accepted run.\n  Run the pipeline once; its flags are then listed here.\n\n"},
		"problem":       {problem: "the read was refused", want: "PIPELINE FLAGS\n  Not shown: the read was refused\n\n"},
	} {
		t.Run(label, func(t *testing.T) {
			schema := runspec.PipelinePresentation{Name: "demo"}
			if tt.found != nil {
				schema.Args = tt.found.Flags
			}
			var out strings.Builder
			printPipelineHelp(&out, schema, tt.found, tt.problem)
			_, after, _ := strings.Cut(out.String(), "\n\n")
			section, _, ok := strings.Cut(after, "SPARKWING FLAGS\n")
			if !ok || section != tt.want {
				t.Fatalf("flags section = %q, want %q", section, tt.want)
			}
		})
	}
}

func requireNoFlagCompletion(t *testing.T) {
	t.Helper()
	var completion strings.Builder
	if err := runInternalCompletePipelineFlags(&completion, []string{"demo"}); err != nil || completion.Len() != 0 {
		t.Fatalf("completion=%q err=%v", completion.String(), err)
	}
}

func TestPipelineHelpWithoutAnAcceptedRunSaysFlagsAreUnknown(t *testing.T) {
	home := shortHome(t)
	dir := flagProject(t)
	serveAcceptedRuns(t, home, []controllerwire.RunDetail{acceptedRun(3, "acme/repo", nil, "unsealed")})
	out := helpText(t, dir)
	for _, want := range []string{
		"DESCRIPTION\n  does the demo",
		"sparkwing run demo [sparkwing flags] [-- pipeline flags]\n",
		"Not known yet: the newest 5 runs",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("help is missing %q:\n%s", want, out)
		}
	}
	requireNoFlagCompletion(t)
}

func TestPipelineHelpWithoutAControllerSaysSoAndSucceeds(t *testing.T) {
	shortHome(t)
	dir := flagProject(t)
	out := helpText(t, dir)
	if !strings.Contains(out, "PIPELINE FLAGS\n  Not shown: no local controller is running for home ") {
		t.Fatalf("help:\n%s", out)
	}
	if !strings.Contains(out, "; "+startLocalControllerHint()+"\n") {
		t.Fatalf("help does not say how to start a controller:\n%s", out)
	}
	requireNoFlagCompletion(t)
}

func TestPipelineHelpFailsWhenTheControllerCannotBeRead(t *testing.T) {
	for label, tt := range map[string]struct {
		list http.HandlerFunc
		want string
	}{
		"refused": {want: "the read was refused", list: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			if _, err := w.Write([]byte(`{"error":{"code":"forbidden","message":"the read was refused"}}`)); err != nil {
				t.Error(err)
			}
		}},
		"no answer": {want: "context deadline exceeded", list: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
	} {
		t.Run(label, func(t *testing.T) {
			home := shortHome(t)
			dir := flagProject(t)
			serveRunList(t, home, tt.list)
			var err error
			out := captureStdout(t, func() { err = runSelectedHelp(dir, "demo", runFlags{}) })
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v", err)
			}
			if !strings.Contains(out, "PIPELINE FLAGS\n  Not shown: ") || !strings.Contains(out, tt.want) || !strings.Contains(out, "SPARKWING FLAGS") {
				t.Fatalf("help:\n%s", out)
			}
			requireNoFlagCompletion(t)
		})
	}
}

func TestPipelineFlagsComeFromTheLastAcceptedRunAndNameItsRepository(t *testing.T) {
	home := shortHome(t)
	dir := flagProject(t)
	now := time.Unix(1700000000, 0)
	serveAcceptedRuns(t, home, []controllerwire.RunDetail{
		acceptedRun(8, "acme/repo", nil, "unsealed"),
		acceptedRun(7, "acme/elsewhere", &now, "target"),
		acceptedRun(6, "acme/repo", &now, "older"),
	})
	out := helpText(t, dir)
	if !strings.Contains(out, "PIPELINE FLAGS (after --), as of run #7 in acme/elsewhere; the source may have changed since\n") || !strings.Contains(out, "--target <string>") || strings.Contains(out, "older") {
		t.Fatalf("help:\n%s", out)
	}
	var completion strings.Builder
	if err := runInternalCompletePipelineFlags(&completion, []string{"demo"}); err != nil {
		t.Fatal(err)
	}
	if got, want := completion.String(), "--target\t[arg, optional] the target (as of run #7 in acme/elsewhere)\n"; got != want {
		t.Fatalf("completion=%q want=%q", got, want)
	}
	if _, err := os.Stat(filepath.Join(home, "environments")); !os.IsNotExist(err) {
		t.Fatalf("help prepared a pipeline process: %v", err)
	}
}
