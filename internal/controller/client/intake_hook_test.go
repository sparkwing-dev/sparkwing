package client

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestCreateRunSendsTheHookOnlyAsAHeader(t *testing.T) {
	response, err := json.Marshal(controllerwire.CreateRunResponse{RunID: "hook-run"})
	if err != nil {
		t.Fatal(err)
	}
	for name, hook := range map[string]runspec.Hook{"manual": "", "pre-commit": runspec.HookPreCommit} {
		t.Run(name, func(t *testing.T) {
			var headers [][]string
			var bodies [][]byte
			c := testEngine(t, func(r *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				headers, bodies = append(headers, r.Header.Values(controllerwire.HookHeader)), append(bodies, body)
				return engineResponse(http.StatusCreated, string(response)), nil
			})
			request := controllerwire.CreateRunRequest{IdempotencyKey: "hook-key", Hook: hook}
			request.Request.Pipeline = "gate"
			if _, err := c.CreateRun(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			manual := request
			manual.Hook = ""
			want, err := json.Marshal(manual)
			if err != nil {
				t.Fatal(err)
			}
			if len(bodies) != 1 || !bytes.Equal(bodies[0], want) || bytes.Contains(bodies[0], []byte(`"hook"`)) {
				t.Fatalf("intake bodies = %q, want one manual-run body %s", bodies, want)
			}
			var wantHeader []string
			if hook != "" {
				wantHeader = []string{string(hook)}
			}
			if !slices.Equal(headers[0], wantHeader) {
				t.Fatalf("hook header = %q, want %q", headers[0], wantHeader)
			}
		})
	}
}

func TestCreateRunResendsTheHookHeaderOnRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		response, err := json.Marshal(controllerwire.CreateRunResponse{RunID: "hook-run"})
		if err != nil {
			t.Fatal(err)
		}
		var headers [][]string
		var keys, bodies []string
		c := testEngine(t, func(r *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			headers = append(headers, r.Header.Values(controllerwire.HookHeader))
			keys, bodies = append(keys, r.Header.Get("Idempotency-Key")), append(bodies, string(body))
			if len(bodies) == 1 {
				return engineResponse(http.StatusServiceUnavailable, `{"error":{"code":"unavailable","message":"the controller stopped before answering"}}`), nil
			}
			return engineResponse(http.StatusOK, string(response)), nil
		})
		request := controllerwire.CreateRunRequest{IdempotencyKey: "hook-key", Hook: runspec.HookPrePush}
		request.Request.Pipeline = "gate"
		got, err := c.CreateRun(t.Context(), request)
		if err != nil || got.RunID != "hook-run" || len(bodies) != 2 {
			t.Fatalf("recovered intake = %+v, %v after %d attempts", got, err, len(bodies))
		}
		for attempt := range bodies {
			if !slices.Equal(headers[attempt], []string{"pre-push"}) || keys[attempt] != "hook-key" || bodies[attempt] != bodies[0] {
				t.Fatalf("attempt %d changed its intake identity: header=%q key=%q", attempt, headers[attempt], keys[attempt])
			}
		}
	})
}

func TestCreateRunSendsUncommittedChangesOnlyAsAHeader(t *testing.T) {
	response, err := json.Marshal(controllerwire.CreateRunResponse{RunID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	var bodies [][]byte
	for _, uncommitted := range []bool{false, true} {
		var headers []string
		c := testEngine(t, func(r *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			headers, bodies = r.Header.Values(controllerwire.UncommittedChangesHeader), append(bodies, body)
			return engineResponse(http.StatusCreated, string(response)), nil
		})
		request := controllerwire.CreateRunRequest{IdempotencyKey: "key"}
		request.Request.Pipeline, request.Request.Source.WorkingTree, request.Request.Source.UncommittedChanges = "ci", true, uncommitted
		if _, err := c.CreateRun(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		if sent := slices.Equal(headers, []string{"true"}); sent != uncommitted || !sent && headers != nil {
			t.Fatalf("header = %q for uncommitted=%t", headers, uncommitted)
		}
	}
	// safety: a controller refuses body fields it does not know, so an earlier one must see an ordinary body.
	if !bytes.Equal(bodies[0], bodies[1]) || bytes.Contains(bodies[1], []byte("uncommitted_changes")) {
		t.Fatalf("intake body changed with the checkout: %q", bodies)
	}
}

func TestPublishLocalRunSendsNoHook(t *testing.T) {
	finished := time.Now()
	var local runstate.LocalPublication
	local.Run.ID, local.Run.Spec, local.Run.FinishedAt = "local-run", &runspec.Spec{}, &finished
	local.Run.Request.Request = runspec.Request{Version: 1, Pipeline: "gate", Mode: runspec.IntakeExecute, Origin: runspec.OriginLocal, Dispatch: runspec.DispatchHost, Hook: runspec.HookPreCommit}
	local.Run.Request.Request.Source.UncommittedChanges = true
	var headers [][]string
	var bodies [][]byte
	options := EngineOptions{URL: "http://controller", HTTP: &http.Client{Transport: engineTransport(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		headers, bodies = append(headers, r.Header.Values(controllerwire.HookHeader)), append(bodies, body)
		return engineResponse(http.StatusBadRequest, `{"error":{"code":"bad_request","message":"intake inspected"}}`), nil
	})}}
	if _, err := PublishLocalRun(t.Context(), options, PublicationInput{State: local}); err == nil {
		t.Fatal("publication continued past a refused intake")
	}
	// safety: the profile controller may be older than the local one, so a published run names no hook anywhere.
	if len(bodies) != 1 || headers[0] != nil || bytes.Contains(bodies[0], []byte(`"hook"`)) || bytes.Contains(bodies[0], []byte("uncommitted_changes")) {
		t.Fatalf("publication intake carried a field an earlier controller refuses: headers=%q bodies=%q", headers, bodies)
	}
}
