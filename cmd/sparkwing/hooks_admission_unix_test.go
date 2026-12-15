//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestRenderedHooksNameThemselvesToEveryPipeline(t *testing.T) {
	for _, hook := range []string{"pre-commit", "pre-push", "post-commit"} {
		t.Run(hook, func(t *testing.T) {
			bin := t.TempDir()
			writeExec(t, filepath.Join(bin, "sparkwing"), "#!/bin/sh\nprintf '<%s>\\n' \"${"+gateHookVar+"-unset}\"\n")
			command := exec.CommandContext(t.Context(), "sh", "-c", renderHookScript(hook, []string{"first", "second"})+"printf '<%s>\\n' \"${"+gateHookVar+"-unset}\"\n")
			command.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
			raw, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("hook: %v\n%s", err, raw)
			}
			want := "<" + hook + ">\n<" + hook + ">\n"
			if hook != "post-commit" {
				want += "<unset>\n"
			}
			if string(raw) != want {
				t.Fatalf("hook context = %q, want %q", raw, want)
			}
		})
	}
}

func TestDispatchTakesTheHookMarkerOutOfItsEnvironment(t *testing.T) {
	t.Cleanup(func() { startupGateHook = "" })
	t.Setenv("SPARKWING_HOME", t.TempDir())
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	for value, want := range map[string]runspec.Hook{"pre-commit": runspec.HookPreCommit, "commit-msg": "", "": ""} {
		t.Setenv(gateHookVar, value)

		_ = runSparkwing([]string{"run"})

		if got, ok := os.LookupEnv(gateHookVar); ok {
			t.Errorf("%s=%q survived dispatch as %q; the controller and every pipeline process would inherit it", gateHookVar, value, got)
		}
		if startupGateHook != want {
			t.Errorf("%s=%q took hook %q, want %q", gateHookVar, value, startupGateHook, want)
		}
		if flags, _ := parseRunFlagsArgs(nil); flags.hook != want {
			t.Errorf("%s=%q left run flags with hook %q, want %q", gateHookVar, value, flags.hook, want)
		}
		replayed := slices.Contains(toolchainEnvironment(), gateHookVar+"="+string(want))
		if replayed != (want != "") {
			t.Errorf("%s=%q: a selected engine receives the hook = %v", gateHookVar, value, replayed)
		}
	}
}

func TestHookRunSealsItsHookFromOneHeaderSubmission(t *testing.T) {
	for name, hook := range map[string]runspec.Hook{"manual": "", "pre-commit": runspec.HookPreCommit, "post-commit": runspec.HookPostCommit} {
		t.Run(name, func(t *testing.T) {
			input := localTestPreparation(t, localTestAward(t))
			request, err := prepareLocalRunRequest(t.Context(), input, runFlags{detached: true, hook: hook}, nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			// safety: an older controller decodes intake strictly, so the body must stay what a manual run sends.
			if bytes.Contains(body, []byte(`"hook"`)) {
				t.Fatalf("intake body names the hook: %s", body)
			}
			state, engine, submissions := hookIntake(t)
			created, err := engine.CreateRun(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			if *submissions != 1 {
				t.Fatalf("intake took %d submissions, want 1", *submissions)
			}
			if got := sealedHook(t, state, created.RunID); got != hook {
				t.Fatalf("sealed hook = %q, want %q", got, hook)
			}
		})
	}
}

func TestIntakeTakesTheHookOnlyFromOneKnownHeader(t *testing.T) {
	request, err := prepareLocalRunRequest(t.Context(), localTestPreparation(t, localTestAward(t)), runFlags{detached: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	older, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	named := request
	named.Request.Hook = runspec.HookPreCommit
	bodyHook, err := json.Marshal(named)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		body   []byte
		header []string
		want   runspec.Hook
	}{
		{"older client", older, nil, ""},
		{"known header", older, []string{"pre-push"}, runspec.HookPrePush},
		{"unknown header", older, []string{"pre-rebase"}, ""},
		{"empty header", older, []string{""}, ""},
		{"repeated header", older, []string{"pre-commit", "pre-push"}, ""},
		{"body without header", bodyHook, nil, ""},
		{"header with a body value", bodyHook, []string{"post-commit"}, runspec.HookPostCommit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, server := hookIntakeServer(t)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/runs", bytes.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			for _, value := range tc.header {
				r.Header.Add(controllerwire.IntakeHookHeader, value)
			}
			w := httptest.NewRecorder()
			server.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusCreated {
				t.Fatalf("intake HTTP %d: %s", w.Code, w.Body)
			}
			var created controllerwire.CreateRunResponse
			if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			if got := sealedHook(t, state, created.RunID); got != tc.want {
				t.Fatalf("sealed hook = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHookIsPartOfIntakeReplayIdentity(t *testing.T) {
	request, err := prepareLocalRunRequest(t.Context(), localTestPreparation(t, localTestAward(t)), runFlags{detached: true, hook: runspec.HookPreCommit, idempotencyKey: "hook-replay"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	state, engine, submissions := hookIntake(t)
	first, err := engine.CreateRun(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	again, err := engine.CreateRun(t.Context(), request)
	if err != nil || !again.Replayed || again.RunID != first.RunID {
		t.Fatalf("replay with the same hook = %+v, %v; want run %s replayed", again, err, first.RunID)
	}
	manual := request
	manual.Hook = ""
	_, err = engine.CreateRun(t.Context(), manual)
	var refused *apierr.Error
	if !errors.As(err, &refused) || refused.Code != apierr.Conflict {
		t.Fatalf("same key without the hook = %v; want a conflict, not a run of another class", err)
	}
	if *submissions != 3 {
		t.Fatalf("intake took %d submissions, want 3", *submissions)
	}
	if got := sealedHook(t, state, first.RunID); got != runspec.HookPreCommit {
		t.Fatalf("sealed hook = %q after replay", got)
	}
}

func hookIntakeServer(t *testing.T) (*store.Store, *controller.Server) {
	t.Helper()
	state, server, _ := burstIntakeController(t, "http://controller.test")
	server.WithPeerIdentity(func(*http.Request) capability.Subject {
		return capability.Subject{Kind: capability.SubjectLocal, ID: "uid:4346"}
	})
	return state, server
}

func hookIntake(t *testing.T) (*store.Store, controllerwire.Controller, *int) {
	t.Helper()
	state, server := hookIntakeServer(t)
	handler := server.Handler()
	submissions := 0
	engine, err := client.NewEngineClient(client.EngineOptions{URL: "http://controller.test", HTTP: &http.Client{Transport: logRoundTrip(func(r *http.Request) (*http.Response, error) {
		submissions++
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	return state, engine, &submissions
}

func sealedHook(t *testing.T, state *store.Store, run string) runspec.Hook {
	t.Helper()
	tenant, err := state.ForTeam(t.Context(), store.DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	row, err := tenant.ReadRun(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	return row.Request.Request.Hook
}
