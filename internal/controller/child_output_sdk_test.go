package controller_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/quick"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/deployment/deploymenttest"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/quicktest"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
	"github.com/sparkwing-dev/sparkwing/sparkwing"
	sdkserve "github.com/sparkwing-dev/sparkwing/sparkwing/runtime"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type childOutputTransport struct {
	handler http.Handler
	after   func(*http.Request, *httptest.ResponseRecorder)
}

func (c childOutputTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	c.handler.ServeHTTP(w, r)
	if c.after != nil {
		c.after(r, w)
	}
	return w.Result(), nil
}

type childAwaitServices struct {
	sdkserve.Services
	process nodehost.ProcessServices
}

type childWeather struct {
	Weather string `json:"weather"`
	Degrees int    `json:"degrees"`
}

type childWeatherPipeline struct{}

type childWeatherStamp struct {
	sparkwing.Produces[childWeather]
}

func (childWeatherStamp) Work(work *sparkwing.Work) (*sparkwing.WorkStep, error) {
	return sparkwing.Step(work, "run", func(context.Context) (childWeather, error) {
		return childWeather{Weather: "clear", Degrees: 72}, nil
	}), nil
}

func (childWeatherPipeline) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	sparkwing.Job(plan, "stamp", childWeatherStamp{})
	return nil
}

func init() {
	sparkwing.Register[sparkwing.NoInputs]("child-output-weather-fixture", func() sparkwing.Pipeline[sparkwing.NoInputs] { return childWeatherPipeline{} })
}

func (s childAwaitServices) RunPipeline(ctx context.Context, request sdkserve.ChildRequest) (json.RawMessage, error) {
	run, err := s.process.StartChild(ctx, capability.Authorized{}, nodehost.ChildRequest{Pipeline: request.Pipeline, Args: request.Args})
	if err != nil {
		return nil, err
	}
	result, err := s.process.AwaitChild(ctx, capability.Authorized{}, run, request.Job, time.Minute)
	return result.Output, err
}

func TestRunAndAwaitChildOutputThroughLocalController(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	objectDirectory := t.TempDir()
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: objectDirectory, Endpoint: "http://local", SigningKey: bytes.Repeat([]byte{42}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	var server *controller.Server
	e, _, root := controller.EngineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim, capability.TriggersClaim}, store.WithPolicies(func(st *store.Store) (store.Policies, error) {
		server = controller.New(st, nil).WithDataObjects(objects)
		policies := server.StorePolicies()
		policies.ClaimProfiles = childOutputCapacity{}
		return policies, nil
	}))
	if _, err := teststore.SQL(t, e.Store).ExecContext(ctx, `UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, []byte(`{"id":"job","children":[{"pipeline":"weather-report"}]}`)); err != nil {
		t.Fatal(err)
	}

	handler := server.WithEngineController(e.EngineController).HTTP().API
	parent := controller.EngineClaimHTTP(t, handler, root, "POST", "/api/v1/runners/claim", `{"runner_version":"v1.2.3","kinds":["node"]}`, 200)
	var award struct {
		Claim struct {
			Capability string `json:"capability"`
		} `json:"claim"`
	}
	if err := json.Unmarshal(parent.Body.Bytes(), &award); err != nil {
		t.Fatal(err)
	}
	controller.EngineAdmitBearer(t, e.Store, award.Claim.Capability)
	controller.EngineClaimHTTP(t, handler, award.Claim.Capability, "POST", "/api/v1/runs/run/jobs/job/transition", `{"to":"running","cause":"start","source_attempt":0}`, 200)
	transport := &childOutputTransport{handler: handler}
	httpClient := &http.Client{Transport: transport}
	options := client.EngineOptions{URL: "http://local", HTTP: httpClient, Bearer: func(context.Context) (string, error) { return award.Claim.Capability, nil }}
	host, err := client.NewNodeHostClient(options, "run", "job")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	})
	remote, err := client.NewEngineClient(options)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := host.Principal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state, err := nodehost.NewRemoteHostStore(remote, host, principal.Capability.UnitID, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	cfg := nodehost.WithClient(nodehost.NativeConfig{Store: state}, host)
	services, err := cfg.Services(ctx, principal, nodewire.JobSpec{ID: "job"})
	if err != nil {
		t.Fatal(err)
	}
	var childID string
	transport.after = func(r *http.Request, w *httptest.ResponseRecorder) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/children") || w.Code != http.StatusCreated {
			return
		}
		var child struct {
			RunID string `json:"run_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &child); err != nil {
			t.Fatal(err)
		}
		childID = child.RunID
		finishChildOutput(t, e.Store, handler, httpClient, child.RunID)
		childOutputSQL(t, e.Store, `UPDATE runs SET status='success',finished_at=? WHERE team='a' AND id=?`, time.Now().UnixNano(), child.RunID)
	}
	sdkContext := sdkserve.DefaultOperations.Context(ctx, nodewire.RunContext{RunID: "run"}, nodewire.RunnerIdentity{}, childAwaitServices{process: services})
	got, err := sparkwing.RunAndAwait[childWeather, sparkwing.NoInputs](sdkContext, "weather-report", "stamp")
	if err != nil || got != (childWeather{Weather: "clear", Degrees: 72}) {
		t.Fatalf("typed child output: %+v: %v", got, err)
	}
	tenant, err := e.Store.ForTeam(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	a := capability.Authorized{Principal: principal, Target: capability.Target{Team: "a", RunID: "run", ChildRunID: childID, NodeID: "stamp"}}
	metadata, err := tenant.ReadChildOutput(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("current creating job only", func(t *testing.T) {
		property := func(input []byte, dimension uint8) bool {
			changed := a
			noise := fmt.Sprintf("foreign-%x", sha256.Sum256(input))
			switch dimension % 8 {
			case 0:
				changed.Target.Team = noise
			case 1:
				changed.Target.RunID = noise
			case 2:
				changed.Target.ChildRunID = noise
			case 3:
				changed.Target.NodeID = noise
			case 4:
				childOutputSQL(t, e.Store, `UPDATE nodes SET generation=generation+1 WHERE team='a' AND run_id='run' AND node_id='job'`)
				defer childOutputSQL(t, e.Store, `UPDATE nodes SET generation=generation-1 WHERE team='a' AND run_id='run' AND node_id='job'`)
			case 5:
				childOutputSQL(t, e.Store, `UPDATE nodes SET claimed_by=? WHERE team='a' AND run_id='run' AND node_id='job'`, noise)
				defer childOutputSQL(t, e.Store, `UPDATE nodes SET claimed_by=? WHERE team='a' AND run_id='run' AND node_id='job'`, principal.Capability.Binding.Holder)
			case 6:
				childOutputSQL(t, e.Store, `UPDATE runs SET cancel_requested_at=1 WHERE team='a' AND id='run'`)
				defer childOutputSQL(t, e.Store, `UPDATE runs SET cancel_requested_at=NULL WHERE team='a' AND id='run'`)
			case 7:
				defer revokeUntilReturn(t, ctx, e.Store, principal.Capability.Prefix)()
			}
			object, err := tenant.ReadChildOutput(ctx, changed)
			if dimension%8 == 7 && !authorityEnded(err) {
				t.Logf("revoked reader was refused as: %v", err)
				return false
			}
			return err != nil && object == (blob.Blob{})
		}
		if err := quick.Check(property, quicktest.Config(&quick.Config{MaxCount: 64})); err != nil {
			t.Fatal(err)
		}
	})
	path := "/api/v1/runs/run/children/" + childID + "/jobs/stamp/output"
	controller.EngineClaimHTTP(t, handler, award.Claim.Capability, "GET", path, "", 200)
	controller.EngineClaimHTTP(t, handler, root, "GET", path, "", 403)
	key, err := blob.ObjectKey(metadata.Team, metadata.Digest)
	if err != nil {
		t.Fatal(err)
	}
	objectPath := filepath.Join(objectDirectory, filepath.FromSlash(key))
	if err := os.WriteFile(objectPath, bytes.Repeat([]byte{'x'}, int(metadata.Size)), 0o600); err != nil {
		t.Fatal(err)
	}
	controller.EngineClaimHTTP(t, handler, award.Claim.Capability, "GET", path, "", 422)
	if err := os.Remove(objectPath); err != nil {
		t.Fatal(err)
	}
	controller.EngineClaimHTTP(t, handler, award.Claim.Capability, "GET", path, "", 404)
}

func authorityEnded(err error) bool {
	var refusal *apierr.Error
	return errors.As(err, &refusal) && refusal.Code == hosterr.Unauthenticated && refusal.Message == "authority has ended"
}

func revokeUntilReturn(t *testing.T, ctx context.Context, st *store.Store, prefix string) func() {
	t.Helper()
	var issued []byte
	if err := teststore.SQL(t, st).QueryRowContext(ctx, `SELECT authority_json FROM capabilities WHERE prefix=?`, prefix).Scan(&issued); err != nil {
		t.Fatal(err)
	}
	teststore.RevokeCredential(t, ctx, st, prefix)
	return func() {
		if _, err := teststore.SQL(t, st).ExecContext(context.WithoutCancel(ctx), `UPDATE capabilities SET revoked_at=NULL,authority_json=? WHERE prefix=?`, issued, prefix); err != nil {
			t.Fatal(err)
		}
	}
}

func childOutputSQL(t *testing.T, st *store.Store, query string, args ...any) {
	t.Helper()
	if _, err := teststore.SQL(t, st).ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

type childOutputCapacity struct{}

func (childOutputCapacity) ResolveClaimProfile(context.Context, capability.Principal) (match.Profile, error) {
	return match.Profile{}, nil
}

func finishChildOutput(t *testing.T, st *store.Store, handler http.Handler, httpClient *http.Client, run string) {
	t.Helper()
	if _, err := teststore.SQL(t, st).ExecContext(t.Context(), `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES ('a',?,'stamp','pending',1,?,?)`, run, []byte(`{"id":"stamp"}`), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedNodeReady(st, t.Context(), run, "stamp"); err != nil {
		t.Fatal(err)
	}
	claim, err := st.AsOperator().ClaimUnit(t.Context(), store.UnitDemand{CapabilityPrefix: "root", Target: &store.UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(run), NodeID: "stamp"}})
	if err != nil {
		t.Fatal(err)
	}
	raw := string(claim.Bearer)
	path := "/api/v1/runs/" + run + "/jobs/stamp/transition"
	controller.EngineAdmitBearer(t, st, raw)
	controller.EngineClaimHTTP(t, handler, raw, "POST", path, `{"to":"running","cause":"start","source_attempt":0}`, 200)
	host, err := client.NewNodeHostClient(client.EngineOptions{URL: "http://local", HTTP: httpClient, Bearer: func(context.Context) (string, error) { return raw, nil }}, run, "stamp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	})
	principal, err := st.AsOperator().LookupCapability(t.Context(), sha256.Sum256(claim.Bearer))
	if err != nil {
		t.Fatal(err)
	}
	storage, err := host.BindStorage(t.Context(), principal)
	if err != nil {
		t.Fatal(err)
	}
	ops := sdkserve.DefaultOperations
	built, _, err := ops.Plan(t.Context(), "child-output-weather-fixture", map[string]string{}, nodewire.RunContext{RunID: run, Pipeline: "weather-report"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := ops.RunStep(ops.Context(t.Context(), nodewire.RunContext{RunID: run}, nodewire.RunnerIdentity{}, nil), built, nodewire.Request{Job: "stamp", Step: "run", Attempt: 1, Settled: []string{}})
	if err != nil || result.Outcome != "success" {
		t.Fatalf("child stamp: %+v: %v", result, err)
	}
	tenant, err := st.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := tenant.ReadSnapshot(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	record, err := (blob.OutputData{Bytes: storage.Bytes, Records: storage.Records, Authority: storage.Authority, Identity: storage.Authority.Upload.Value, Pipeline: snapshot.Run.Request.Request.Pipeline}).Put(t.Context(), result.Output)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"to": "success", "cause": "report", "source_attempt": 1, "result": map[string]any{"outcome": "success", "output": record.Key}})
	if err != nil {
		t.Fatal(err)
	}
	controller.EngineClaimHTTP(t, handler, raw, "POST", path, string(body), 200)
}

func TestJobOutputThroughNativeClientAndCurrentReadSet(t *testing.T) {
	objectDirectory := t.TempDir()
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: objectDirectory, Endpoint: "http://local", SigningKey: bytes.Repeat([]byte{42}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	cipher, err := secrets.NewCipher(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	var server *controller.Server
	e, _, root := controller.EngineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim, capability.TriggersClaim}, store.WithPolicies(func(st *store.Store) (store.Policies, error) {
		server = controller.NewDeployment(st, deploymenttest.Team(t), nil).WithSecretsCipher(cipher).WithDataObjects(objects)
		policies := server.StorePolicies()
		policies.ClaimProfiles = childOutputCapacity{}
		return policies, nil
	}))

	handler := server.WithEngineController(e.EngineController).HTTP().API
	claim := controller.EngineClaimHTTP(t, handler, root, "POST", "/api/v1/runners/claim", `{"runner_version":"v1.2.3","kinds":["node"]}`, 200)
	var award struct {
		Claim struct {
			Capability string `json:"capability"`
		} `json:"claim"`
	}
	if err := json.Unmarshal(claim.Body.Bytes(), &award); err != nil {
		t.Fatal(err)
	}
	raw := award.Claim.Capability
	controller.EngineAdmitBearer(t, e.Store, raw)
	controller.EngineClaimHTTP(t, handler, raw, "POST", "/api/v1/runs/run/jobs/job/transition", `{"to":"running","cause":"start","source_attempt":0}`, 200)
	httpClient := &http.Client{Transport: childOutputTransport{handler: handler}}
	finishChildOutput(t, e.Store, handler, httpClient, "run")
	childOutputSQL(t, e.Store, `UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, []byte(`{"id":"job","deps":["stamp"]}`))
	options := client.EngineOptions{URL: "http://local", HTTP: httpClient, Bearer: func(context.Context) (string, error) { return raw, nil }}
	host, err := client.NewNodeHostClient(options, "run", "job")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	})
	principal, err := host.Principal(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	process, err := host.ProcessClient(t.Context(), principal, "job")
	if err != nil {
		t.Fatal(err)
	}
	output, err := process.Output(t.Context(), "run", "stamp")
	if err != nil || string(output) != `{"weather":"clear","degrees":72}` {
		t.Fatalf("output = %s: %v", output, err)
	}
	t.Run("delegated process", func(t *testing.T) {
		authorities, err := nodehost.NewProcessAuthorities(nodehost.ProcessAuthorityDependencies{Parent: host, Bindings: host})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = authorities.Close() })
		router := routepolicy.New(routepolicy.Authorization{Authenticator: capability.NewAuthenticator(authorities), Bindings: authorities})
		if err := nodehost.RegisterProcessServices(router, authorities.Resolve); err != nil {
			t.Fatal(err)
		}
		loopback := httptest.NewServer(router)
		t.Cleanup(loopback.Close)
		processes := nodehost.NativeProcesses{Authorities: authorities, Masks: nodehost.NewMaskRegistry(secrets.NewMasker()), URL: loopback.URL}
		binding := principal.Capability.Binding
		binding.Attempt = 1
		data := principal.Capability.Data
		if data != nil {
			copy := *data
			copy.Attempt = 1
			data = &copy
		}
		grant, err := processes.Delegate(t.Context(), capability.CredentialLookup{Class: capability.CredentialBearer, Audience: capability.Controller, Digest: principal.Capability.Digest}, capability.DelegateSpec{Parent: principal.Authority, Audience: capability.NodeHost, Binding: binding, Grants: principal.Capability.Grants, Repositories: principal.Capability.Repositories, Data: data, ExpiresAt: principal.Capability.ExpiresAt}, nodehost.ProcessServices{
			RunID: "run", Job: nodewire.JobSpec{ID: "job", Needs: []string{"stamp"}},
			Output: func(ctx context.Context, _ capability.Authorized, job string) (json.RawMessage, error) {
				return process.Output(ctx, "run", job)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = grant.Revoke() })
		for _, declared := range []bool{true, false} {
			if !declared {
				childOutputSQL(t, e.Store, `UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, []byte(`{"id":"job"}`))
			}
			request := httptest.NewRequest(http.MethodGet, "/node/v1/jobs/stamp/output", nil)
			request.Header.Set("Authorization", "Bearer "+grant.Binding.Routes.Bearer)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			want := http.StatusForbidden
			if declared {
				want = http.StatusOK
			}
			childOutputSQL(t, e.Store, `UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, []byte(`{"id":"job","deps":["stamp"]}`))
			if response.Code != want || declared && !strings.Contains(response.Body.String(), `"degrees":72`) {
				t.Fatalf("process output declared=%t: HTTP %d %s", declared, response.Code, response.Body)
			}
		}
		forbidden := func(err error) bool {
			var failure *apierr.Error
			return errors.As(err, &failure) && failure.Code == hosterr.Forbidden
		}
		for _, target := range []capability.Target{{Team: "b", RunID: "run", NodeID: "stamp"}, {Team: "a", RunID: "other", NodeID: "stamp"}} {
			if _, err := host.ReadAuthentication(t.Context(), capability.CredentialLookup{Class: capability.CredentialBearer, Audience: capability.Controller, Digest: principal.Capability.Digest}, capability.RequestEvidence{Target: target}); !forbidden(err) {
				t.Fatalf("foreign target authentication: %+v %v", target, err)
			}
			if err := host.CheckBinding(t.Context(), principal, capability.BindReadSet, target); !forbidden(err) {
				t.Fatalf("foreign output binding: %+v %v", target, err)
			}
		}
		if err := host.CheckBinding(t.Context(), principal, capability.BindOwnNode, capability.Target{Team: "a", RunID: "run", NodeID: "stamp"}); !forbidden(err) {
			t.Fatalf("dependency ownership binding: %v", err)
		}
		t.Run("go", func(t *testing.T) {
			proveGoDependencyOutput(t, grant.Binding, "dependency-output-fixture", `{"weather":"clear","degrees":72}`)
		})
		t.Run("typescript", func(t *testing.T) {
			node := testenv.Tool(t, "node")
			routes, err := json.Marshal(grant.Binding.Routes)
			if err != nil {
				t.Fatal(err)
			}
			module, err := filepath.Abs("../../sdk/typescript/src/routes.ts")
			if err != nil {
				t.Fatal(err)
			}
			script := `const { NodeRoutes } = await import(process.argv[1]); const routes = new NodeRoutes(JSON.parse(process.argv[2])); const output = await routes.output("stamp", new AbortController().signal); if (output.weather !== "clear" || output.degrees !== 72) throw new Error(JSON.stringify(output));`
			if output, err := exec.CommandContext(t.Context(), node, "--input-type=module", "-e", script, module, string(routes)).CombinedOutput(); err != nil {
				t.Fatalf("TypeScript dependency output: %v\n%s", err, output)
			}
		})
		for _, tc := range []struct {
			name, goWant, tsCheck string
			remove                func(t *testing.T) func()
		}{
			{
				name: "absent output is an optional miss", goWant: `{"weather":"absent","degrees":0}`, tsCheck: `if (value !== undefined) throw new Error(JSON.stringify(value));`,
				remove: func(t *testing.T) func() {
					var record []byte
					if err := teststore.SQL(t, e.Store).QueryRowContext(t.Context(), `SELECT output_record FROM nodes WHERE team='a' AND run_id='run' AND node_id='stamp'`).Scan(&record); err != nil {
						t.Fatal(err)
					}
					childOutputSQL(t, e.Store, `UPDATE nodes SET output_record=NULL WHERE team='a' AND run_id='run' AND node_id='stamp'`)
					return func() {
						childOutputSQL(t, e.Store, `UPDATE nodes SET output_record=? WHERE team='a' AND run_id='run' AND node_id='stamp'`, record)
					}
				},
			},
			{
				name: "missing bytes behind a live record fail the reader", goWant: "failed: blob is absent or tombstoned", tsCheck: `throw new Error("lost bytes read as " + JSON.stringify(value));`,
				remove: func(t *testing.T) func() {
					var moved []string
					if err := filepath.WalkDir(objectDirectory, func(path string, entry fs.DirEntry, err error) error {
						if err != nil || !entry.Type().IsRegular() {
							return err
						}
						moved = append(moved, path)
						return os.Rename(path, path+".aside")
					}); err != nil {
						t.Fatal(err)
					}
					return func() {
						for _, path := range moved {
							if err := os.Rename(path+".aside", path); err != nil {
								t.Error(err)
							}
						}
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				restore := tc.remove(t)
				defer restore()
				if _, err := process.Output(t.Context(), "run", "stamp"); err == nil {
					t.Fatal("a missing output returned a value")
				}
				proveGoDependencyOutput(t, grant.Binding, "optional-output-fixture", tc.goWant)
				node := testenv.Tool(t, "node")
				routes, err := json.Marshal(grant.Binding.Routes)
				if err != nil {
					t.Fatal(err)
				}
				routesModule, err := filepath.Abs("../../sdk/typescript/src/routes.ts")
				if err != nil {
					t.Fatal(err)
				}
				planModule, err := filepath.Abs("../../sdk/typescript/src/plan.ts")
				if err != nil {
					t.Fatal(err)
				}
				script := `const { NodeRoutes } = await import(process.argv[1]); const { refTo } = await import(process.argv[2]); const routes = new NodeRoutes(JSON.parse(process.argv[3])); const signal = new AbortController().signal; let value; try { value = await refTo({ id: "stamp" }).tryGet({ output: (job) => routes.output(job.id, signal) }); } catch (error) { if (error.code === "blob_missing") process.exit(0); throw error; } ` + tc.tsCheck
				if output, err := exec.CommandContext(t.Context(), node, "--input-type=module", "-e", script, routesModule, planModule, string(routes)).CombinedOutput(); err != nil {
					t.Fatalf("TypeScript optional output: %v\n%s", err, output)
				}
			})
		}
	})
	tenant, err := e.Store.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	a := capability.Authorized{Principal: principal, Target: capability.Target{Team: "a", RunID: "run", NodeID: "stamp"}}
	property := func(noise []byte, dimension uint8) bool {
		changed := a
		foreign := fmt.Sprintf("foreign-%x", sha256.Sum256(noise))
		switch dimension % 7 {
		case 0:
			changed.Target.Team = foreign
		case 1:
			changed.Target.NodeID = foreign
		case 2:
			changed.Target.RunID = foreign
		case 3:
			childOutputSQL(t, e.Store, `UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, []byte(`{"id":"job"}`))
			defer childOutputSQL(t, e.Store, `UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, []byte(`{"id":"job","deps":["stamp"]}`))
		case 4:
			defer revokeUntilReturn(t, t.Context(), e.Store, principal.Capability.Prefix)()
		case 5:
			childOutputSQL(t, e.Store, `UPDATE runs SET cancel_requested_at=1 WHERE team='a' AND id='run'`)
			defer childOutputSQL(t, e.Store, `UPDATE runs SET cancel_requested_at=NULL WHERE team='a' AND id='run'`)
		case 6:
			childOutputSQL(t, e.Store, `UPDATE nodes SET generation=generation+1 WHERE team='a' AND run_id='run' AND node_id='job'`)
			defer childOutputSQL(t, e.Store, `UPDATE nodes SET generation=generation-1 WHERE team='a' AND run_id='run' AND node_id='job'`)
		}
		got, err := tenant.ReadJobOutput(t.Context(), changed)
		if dimension%7 == 4 && !authorityEnded(err) {
			t.Logf("revoked reader was refused as: %v", err)
			return false
		}
		return err != nil && got == (blob.Blob{})
	}
	if err := quick.Check(property, quicktest.Config(&quick.Config{MaxCount: 64})); err != nil {
		t.Fatal(err)
	}
	childOutputSQL(t, e.Store, `INSERT INTO accounts(id,email,created_at,updated_at) VALUES ('output-reader','output-reader@example.test',1,1)`)
	childOutputSQL(t, e.Store, `INSERT INTO memberships(team,account_id,role,created_at) VALUES ('a','output-reader','reader',1)`)
	session, _, _, err := e.Store.AsOperator().CreateAccountSession(t.Context(), store.Account{ID: "output-reader"}, "a", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://local/api/v1/runs/run/jobs/stamp/output", nil)
		r.Header.Set("Authorization", "Session "+session)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := request(); w.Code != 200 {
		t.Fatalf("member read = %d %s", w.Code, w.Body)
	}
	childOutputSQL(t, e.Store, `DELETE FROM memberships WHERE team='a' AND account_id='output-reader'`)
	if w := request(); w.Code != 401 {
		t.Fatalf("removed member read = %d %s", w.Code, w.Body)
	}
	controller.EngineClaimHTTP(t, handler, raw, "GET", "/api/v1/runs/run/jobs/job/output", "", 403)
	controller.EngineClaimHTTP(t, handler, root, "GET", "/api/v1/runs/run/jobs/stamp/output", "", 403)
}
