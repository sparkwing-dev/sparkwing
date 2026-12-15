//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type planningController struct {
	t        *testing.T
	options  client.EngineOptions
	engine   controllerwire.Controller
	checkout string
	sha      string
	plans    [][]string
	override []string
}

func newPlanningController(t *testing.T) *planningController {
	t.Helper()
	c := &planningController{t: t}
	options := productionLocalPolicyClient(t)
	base := options.HTTP.Transport
	options.HTTP = &http.Client{Transport: logRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && filepath.Base(r.URL.Path) == "plan" {
			if c.override != nil {
				r = r.Clone(r.Context())
				r.Header[http.CanonicalHeaderKey(controllerwire.HookHeader)] = c.override
			}
			c.plans = append(c.plans, r.Header.Values(controllerwire.HookHeader))
		}
		return base.RoundTrip(r)
	})}
	engine, err := client.NewEngineClient(options)
	if err != nil {
		t.Fatal(err)
	}
	c.options, c.engine, c.checkout = options, engine, t.TempDir()
	runSnapshotGit(t, c.checkout, "init", "--quiet", "--object-format=sha1")
	runSnapshotGit(t, c.checkout, "config", "user.name", "Local Test")
	runSnapshotGit(t, c.checkout, "config", "user.email", "local@example.test")
	runSnapshotGit(t, c.checkout, "commit", "--quiet", "--allow-empty", "-m", "source")
	if err := os.MkdirAll(filepath.Join(c.checkout, ".sparkwing"), 0o700); err != nil {
		t.Fatal(err)
	}
	entry, err := source.PrepareCheckout(t.Context(), source.Spec{RepoKey: "git:example.com/acme/repo", LocalCheckout: c.checkout, PipelineDir: ".sparkwing"}, source.Options{Base: procenv.Base{Local: true, Captured: os.Environ()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := entry.Close(); err != nil {
			t.Error(err)
		}
	})
	c.sha = entry.SHA
	return c
}

func (c *planningController) request(key string, hook runspec.Hook, options runspec.Options) controllerwire.CreateRunRequest {
	if !options.Priority.Set {
		options.Priority = flagSetting(0, "priority")
	}
	return controllerwire.CreateRunRequest{IdempotencyKey: key, Hook: hook, Request: runspec.Request{
		Version: 1, Team: string(store.DefaultTeam), Pipeline: "gate",
		Mode: runspec.IntakeExecute, Dispatch: runspec.DispatchHost, Origin: runspec.OriginLocal, Options: options,
		Source: runspec.Source{Ref: c.sha, Location: runspec.SourceLocation{LocalCheckout: c.checkout, PipelineDir: ".sparkwing"}},
		Git:    runspec.Git{Repository: runspec.Repository{Key: "git:example.com/acme/repo"}, SHA: c.sha},
	}}
}

type claimedPlan struct {
	run    string
	owner  controllerwire.Controller
	plan   nodewire.PlanDoc
	sealed runspec.SealedRequest
}

func (c *planningController) claim(key string, hook runspec.Hook, options runspec.Options, code *string) claimedPlan {
	c.t.Helper()
	created, err := c.engine.CreateRun(c.t.Context(), c.request(key, hook, options))
	if err != nil {
		c.t.Fatal("intake:", err)
	}
	award, err := c.engine.Claim(c.t.Context(), controllerwire.ClaimRequest{RunID: created.RunID, Kinds: []capability.UnitKind{capability.UnitTrigger}, RunnerVersion: "v0.92.0"})
	if err != nil || award.Claim == nil {
		c.t.Fatalf("runner claim: %+v: %v", award, err)
	}
	owned := c.options
	owned.Bearer = func(context.Context) (string, error) { return award.Claim.Capability, nil }
	owner, err := client.NewEngineClient(owned)
	if err != nil {
		c.t.Fatal(err)
	}
	if award.Claim.Request.Request.Hook != hook {
		c.t.Fatalf("sealed hook = %q, want %q", award.Claim.Request.Request.Hook, hook)
	}
	return claimedPlan{run: created.RunID, owner: owner, sealed: award.Claim.Request, plan: nodewire.PlanDoc{AdmissionClass: code, Jobs: []nodewire.JobSpec{{ID: "check", Inline: true, Steps: []nodewire.StepSpec{{ID: "run"}}}}}}
}

// safety: a runner that predates hooks drops the unknown request field, so planner "" plans as that runner does.
func (p claimedPlan) submit(t *testing.T, planner runspec.Hook) (controllerwire.PlanAccepted, error) {
	t.Helper()
	request := p.sealed
	request.Request.Hook = planner
	declarations := runspec.CheckoutDeclarations{Version: runspec.CheckoutDeclarationsVersion}
	resolved, err := settings.ResolvePlan(settings.PlanInputs{Request: request, Declarations: declarations, Plan: p.plan, Context: settings.Context{Local: true}})
	if err != nil {
		t.Fatal("runner settings:", err)
	}
	body, err := json.Marshal(p.plan)
	if err != nil {
		t.Fatal(err)
	}
	return p.owner.AcceptPlan(t.Context(), p.run, controllerwire.PlanSubmission{Hook: planner, Declarations: declarations, Plan: body, Resolved: runspec.Resolved{
		Engine: engineid.Identity{Version: "v0.92.0", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v0.92.0"}},
		Args:   map[string]string{}, SecretArgs: []string{}, Settings: resolved, Guards: runspec.Guards{Passed: true},
	}})
}

func flagSetting[T any](value T, key string) runspec.Setting[T] {
	return runspec.Setting[T]{Optional: runspec.Optional[T]{Set: true, Value: value}, Origin: runspec.SettingOrigin{Layer: runspec.LayerFlag, Key: key}}
}

func TestHookRunPlannedByARunnerThatPredatesHooksKeepsItsOrdinaryClass(t *testing.T) {
	c := newPlanningController(t)
	batch := "batch"
	critical := runspec.Options{AdmissionClass: flagSetting("critical", "admission_class")}
	for _, tc := range []struct {
		name      string
		hook      runspec.Hook
		options   runspec.Options
		code      *string
		planner   runspec.Hook
		header    []string
		wantClass string
		wantLayer runspec.Layer
		wantCode  apierr.Code
	}{
		{name: "older runner, pre-commit", hook: runspec.HookPreCommit, wantClass: "normal", wantLayer: runspec.LayerDefault},
		{name: "older runner, post-commit", hook: runspec.HookPostCommit, wantClass: "normal", wantLayer: runspec.LayerDefault},
		{name: "older runner, pipeline code class", hook: runspec.HookPreCommit, code: &batch, wantClass: "batch", wantLayer: runspec.LayerCode},
		{name: "older runner, request class", hook: runspec.HookPostCommit, options: critical, wantClass: "critical", wantLayer: runspec.LayerFlag},
		{name: "older runner, manual run", wantClass: "normal", wantLayer: runspec.LayerDefault},
		{name: "current runner, pre-commit", hook: runspec.HookPreCommit, planner: runspec.HookPreCommit, wantClass: "interactive", wantLayer: runspec.LayerDefault},
		{name: "current runner, post-commit", hook: runspec.HookPostCommit, planner: runspec.HookPostCommit, wantClass: "batch", wantLayer: runspec.LayerDefault},
		{name: "current runner, request class", hook: runspec.HookPreCommit, planner: runspec.HookPreCommit, options: critical, wantClass: "critical", wantLayer: runspec.LayerFlag},
		{name: "ordinary settings under the header", hook: runspec.HookPreCommit, header: []string{"pre-commit"}, wantCode: "spec_drift"},
		{name: "empty plan header", hook: runspec.HookPreCommit, header: []string{""}, wantCode: "spec_drift"},
		{name: "repeated plan header", hook: runspec.HookPreCommit, header: []string{"pre-commit", "post-commit"}, wantCode: "spec_drift"},
		{name: "hook settings without the header", hook: runspec.HookPreCommit, planner: runspec.HookPreCommit, header: []string{}, wantCode: "spec_drift"},
		{name: "header names another hook", hook: runspec.HookPreCommit, planner: runspec.HookPrePush, wantCode: "spec_drift"},
		{name: "header on a manual run", planner: runspec.HookPreCommit, wantCode: "spec_drift"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := c.claim(tc.name, tc.hook, tc.options, tc.code)
			c.plans, c.override = nil, tc.header
			accepted, err := plan.submit(t, tc.planner)
			c.override = nil
			if len(c.plans) != 1 {
				t.Fatalf("plan submissions = %d, want 1", len(c.plans))
			}
			if tc.wantCode != "" {
				var refused *apierr.Error
				if !errors.As(err, &refused) || refused.Code != tc.wantCode {
					t.Fatalf("plan acceptance = %v; want %s", err, tc.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatal("plan acceptance:", err)
			}
			class := accepted.Spec.Resolved.Settings.Options.AdmissionClass
			if class.Value != tc.wantClass || class.Origin.Layer != tc.wantLayer {
				t.Fatalf("admission class = %q at %q, want %q at %q", class.Value, class.Origin.Layer, tc.wantClass, tc.wantLayer)
			}
			if accepted.Spec.Request.Request.Hook != tc.hook {
				t.Fatalf("accepted spec hook = %q, want %q", accepted.Spec.Request.Request.Hook, tc.hook)
			}
		})
	}
}

func TestPlanFromARunnerThatPredatesHooksReplaysItsOwnSeal(t *testing.T) {
	c := newPlanningController(t)
	plan := c.claim("replay", runspec.HookPreCommit, runspec.Options{}, nil)
	first, err := plan.submit(t, "")
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := plan.submit(t, "")
	if err != nil {
		t.Fatal("same-generation replay:", err)
	}
	if !replayed.Replayed || replayed.Spec.Hash != first.Spec.Hash || !reflect.DeepEqual(replayed.Spec.Resolved.Settings, first.Spec.Resolved.Settings) {
		t.Fatalf("replay changed the seal: %s, want %s", replayed.Spec.Hash, first.Spec.Hash)
	}
	_, err = plan.submit(t, runspec.HookPreCommit)
	var refused *apierr.Error
	if !errors.As(err, &refused) || refused.Code != "illegal_transition" {
		t.Fatalf("hook plan after the ordinary seal = %v; want illegal_transition", err)
	}
}
