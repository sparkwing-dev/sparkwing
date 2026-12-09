package nodehost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/source/sourcetest"
	"github.com/sparkwing-dev/sparkwing/internal/storage/logseg"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type nativeState struct {
	NativeHostStore
	snapshot store.RunSnapshot
	node     runstate.NodeRow
}

func (s *nativeState) ReadNode(ctx context.Context, _ runspec.NodeRef) (runstate.NodeRow, error) {
	return s.node, context.Cause(ctx)
}

func (s *nativeState) ReadSnapshot(ctx context.Context, _ string) (store.RunSnapshot, error) {
	return s.snapshot, context.Cause(ctx)
}

type nativeEngine struct {
	resolve func(context.Context, engineid.Pin, releaseasset.Target) (engine.Resolved, error)
}

func (e nativeEngine) Resolve(ctx context.Context, pin engineid.Pin, target releaseasset.Target) (engine.Resolved, error) {
	if e.resolve != nil {
		return e.resolve(ctx, pin, target)
	}
	return engine.Resolved{}, errors.New("source boundary")
}

func (nativeEngine) Ensure(context.Context, engineid.Identity, releaseasset.Target) (engine.Resolved, error) {
	return engine.Resolved{}, errors.New("engine boundary")
}

func nativeConfigFixture(t testing.TB) (NativeConfig, *nativeState) {
	t.Helper()
	_, authority, _, _ := localClaimsFixture(t)
	principal := authority.snapshot.Authorities[0].Principal
	home := t.TempDir()
	snapshots, err := NewFileEnvironmentSnapshots(filepath.Join(home, "environments"))
	if err != nil {
		t.Fatal(err)
	}
	seal, err := snapshots.Capture(t.Context(), []string{"RETAINED=registration"})
	if err != nil {
		t.Fatal(err)
	}
	state := &nativeState{snapshot: store.RunSnapshot{Run: store.RunRow{Team: store.DefaultTeam, Execution: runstate.Execution{ID: "run", Request: runspec.SealedRequest{Request: runspec.Request{Team: string(store.DefaultTeam), Env: seal}}}}}}
	return NativeConfig{
		Local: func(runstate.NodeRow) bool { return true }, Home: home, Admission: ComposeStartGate(nil, &LocalAdmission{}, false), Store: state, Parent: authority, Bindings: authority,
		Principal: principal, Refresh: func(context.Context) (capability.Principal, error) { return principal, nil },
		Renew:    func(context.Context, string, bool) (runstate.LeaseBeat, error) { return runstate.LeaseBeat{}, nil },
		Source:   source.Options{Engines: nativeEngine{}, Base: procenv.Base{Local: true}},
		Services: completeServiceFixture,
		Storage: func(context.Context, capability.Principal) (StorageBinding, error) {
			return StorageBinding{}, nil
		},
		Logs: func(context.Context, capability.Principal, blob.LogSubject) (logseg.Uploader, error) {
			return nil, errors.New("unused")
		},
	}, state
}

func TestNativeServicesUsesSharedInterfacesAndCapturedEnvironment(t *testing.T) {
	cfg, state := nativeConfigFixture(t)
	listener := &processListener{closed: make(chan struct{})}
	services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) { return listener, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := services.Close(); err != nil {
			t.Error(err)
		}
	})
	if services.Config.Store.(logHostStore).NativeHostStore != state || !services.Config.Source.Base.Local || !reflect.DeepEqual(services.Config.Source.Base.Captured, []string{"RETAINED=registration"}) {
		t.Fatal("native composition replaced state or captured inputs")
	}
	owner, claimed, evaluator, err := NewNativeHost(services.Config)
	if err != nil || owner == nil || claimed == nil || evaluator == nil {
		t.Fatalf("shared native hosts cannot use the supplied interfaces: %v", err)
	}
}

func TestNativeClaimMemoProbeRequiresLocalControllerAndDirectUnmeteredAward(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		local, nonLocal, metered, wantProbe bool
		delivery                            capability.DeliveryPurpose
	}{
		{name: "hosted", delivery: capability.DeliveryDirect},
		{name: "local", local: true, delivery: capability.DeliveryDirect, wantProbe: true},
		{name: "non-local-subject", local: true, nonLocal: true, delivery: capability.DeliveryDirect},
		{name: "metered", local: true, metered: true, delivery: capability.DeliveryDirect},
		{name: "bootstrap", local: true, delivery: capability.DeliveryBootstrap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, state, host, _ := claimedNodeFixture(t, func(input *NodeInput, deps *ExecutorDependencies) {
				job := input.Accepted.Plan.Jobs[0]
				job.Memo = &nodewire.MemoSpec{Input: &nodewire.MemoInput{Kind: "parts", Parts: []any{"key"}}}
				executorChangeJob(t, input, deps.Store.(*executorStore), job)
			})
			cfg, _ := nativeConfigFixture(t)
			cfg.LocalController = tc.local
			principal := cfg.Principal
			principal.Authority = executorActor(input).Authority
			principal.Capability.Prefix = input.Authority.CapabilityPrefix
			principal.Capability.Unit = capability.UnitNode
			principal.Capability.Purpose = capability.PurposeWork
			principal.Capability.Delivery = tc.delivery
			if tc.nonLocal {
				principal.Capability.Subject.Kind = capability.SubjectMachine
			}
			principal.Capability.Binding = capability.Binding{
				Kind: capability.BindingNode, RunID: input.Accepted.RunID, NodeID: input.NodeID,
				Holder: input.Authority.Holder, Generation: int64(input.Generation),
			}
			principal.Capability.Billing = &capability.BillingProvenance{Metered: tc.metered}
			cfg.Principal = principal
			cfg.Refresh = func(context.Context) (capability.Principal, error) { return principal, nil }
			boundary := errors.New("blocking machine admission reached")
			var tries, waits int
			compute := &LocalAdmission{Daemon: admissionAcquireFunc(func(_ context.Context, req wingwire.AdmissionRequest, _ func(wingwire.Queued)) (Lease, error) {
				if req.NonBlocking {
					tries++
					return nil, &wingdclient.AdmissionError{Key: "capacity", Policy: wingwire.PolicyFail}
				}
				waits++
				return nil, boundary
			})}
			cfg.Admission = ComposeStartGate(host.Admission.state, compute, true)
			listener := &processListener{closed: make(chan struct{})}
			services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) { return listener, nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := services.Close(); err != nil {
					t.Error(err)
				}
			})
			host.Admission = services.Config.Admission
			acquired := 0
			host.Acquire = func(context.Context, source.Spec, source.Options) (*source.Entry, error) {
				acquired++
				return nil, errors.New("source acquired without compute")
			}
			err = host.Execute(t.Context(), input)
			wantTries, wantWaits, wantSource := 0, 1, 0
			if tc.wantProbe {
				wantTries, wantWaits, wantSource = 1, 0, 1
			}
			if tries != wantTries || waits != wantWaits || acquired != wantSource || state.row.Attempt != input.Attempt {
				t.Fatalf("claim before grant: tries=%d waits=%d source=%d attempt=%d: %v", tries, waits, acquired, state.row.Attempt, err)
			}
		})
	}
}

func TestNativeServicesBindsSubmittedValuesBeforeProcessStartup(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "retained", true: "corrupt"}[corrupt], func(t *testing.T) {
			cfg, state := nativeConfigFixture(t)
			const value = "requester-submitted-value"
			cfg.Source.Base = procenv.Base{Ambient: []string{"UNLISTED=ambient-private"}}
			cfg.SubmittedEnv = map[string][]byte{"BUILD_NOTE": []byte(value), "BUILD_EMPTY": {}}
			var err error
			if cfg.SubmitAccept, err = procenv.OperatorSubmitAccept([]string{"BUILD_*"}); err != nil {
				t.Fatal(err)
			}
			state.snapshot.Run.Request.Request.Env, err = runspec.EnvironmentDigest(map[string]string{"BUILD_NOTE": value, "BUILD_EMPTY": ""}, strings.Repeat("5", 64))
			if err != nil {
				t.Fatal(err)
			}
			if corrupt {
				cfg.SubmittedEnv["BUILD_NOTE"] = []byte("changed")
			}
			services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) {
				if corrupt {
					t.Fatal("changed environment reached process transport startup")
				}
				return &processListener{closed: make(chan struct{})}, nil
			})
			if corrupt {
				if err == nil {
					t.Fatal("changed environment was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := services.Close(); err != nil {
					t.Error(err)
				}
			})
			for _, kind := range []procenv.Kind{procenv.Plan, procenv.Install, procenv.Attempt, procenv.Eval} {
				env, err := procenv.Build(kind, services.Config.Source.Base, procenv.Runtime{})
				if err != nil || slices.Contains(slices.Collect(env.Values()), "BUILD_NOTE="+value) == (kind == procenv.Install) || slices.Contains(slices.Collect(env.Values()), "BUILD_EMPTY=") == (kind == procenv.Install) || slices.Contains(slices.Collect(env.Values()), "UNLISTED=ambient-private") {
					t.Fatal("native environment lost private input or used unlisted ambient values", err)
				}
			}
			if !services.Config.Source.Base.Masker.ContainsSecret(value) {
				t.Fatal("native source masks omit submitted value")
			}
		})
	}
}

func TestNativeServicesValidatesPlansForEveryLaunchPlacement(t *testing.T) {
	for _, test := range []struct {
		placement nodeproto.Placement
		origin    runspec.Origin
		dispatch  runspec.Dispatch
		here      bool
		local     bool
	}{
		{nodeproto.PlacementLocal, runspec.OriginLocal, runspec.DispatchHost, false, true},
		{nodeproto.PlacementLocalTriggered, runspec.OriginTrigger, runspec.DispatchHost, false, true},
		{nodeproto.PlacementRunnerHosted, runspec.OriginTrigger, runspec.DispatchHost, false, false},
		{nodeproto.PlacementLauncher, runspec.OriginTrigger, runspec.DispatchController, false, false},
		{nodeproto.PlacementHere, runspec.OriginTrigger, runspec.DispatchHost, true, false},
		{nodeproto.PlacementGitHubActions, runspec.OriginActions, runspec.DispatchHost, false, false},
	} {
		t.Run(string(test.placement), func(t *testing.T) {
			cfg, state := nativeConfigFixture(t)
			request := &state.snapshot.Run.Request.Request
			request.Origin, request.Dispatch = test.origin, test.dispatch
			if test.local {
				root := t.TempDir()
				request.Git.Repository.Key = runspec.RepoKey("local:" + root)
				request.Source.Location = runspec.SourceLocation{LocalCheckout: root, PipelineDir: ".sparkwing"}
			}
			if test.here {
				request.Options.Runner = runspec.Setting[runspec.RunnerSelection]{Optional: runspec.Optional[runspec.RunnerSelection]{Set: true, Value: runspec.RunnerSelection{Kind: runspec.RunnerHere}}}
			}
			listener := &processListener{closed: make(chan struct{})}
			services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) { return listener, nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := services.Close(); err != nil {
					t.Error(err)
				}
			})
			owner, _, _, err := NewNativeHost(services.Config)
			if err != nil {
				t.Fatal(err)
			}
			planning := PlanningInput{Validation: owner.Planning.Validation}
			planned, err := planInitial(t.Context(), planning, func(context.Context) (json.RawMessage, error) {
				return json.RawMessage(`{"jobs":[{"id":"generate","closures":{"generate":["children"]},"steps":[{"id":"run"}]},{"id":"approve","approval":{},"closures":{"skip_if":["condition"]}}],"concurrency":[{"group":"g","scope":"global","capacity":1,"cost":1,"on_limit":"queue"}]}`), nil
			})
			if err != nil || len(planned.Plan.Jobs) != 2 {
				t.Fatalf("native planning: %+v, %v", planned, err)
			}
			if got := owner.Planning.Validation.Placement; got != test.placement || got != store.RequestPlacement(*request) {
				t.Fatalf("native placement = %q, request placement = %q, want %q", got, store.RequestPlacement(*request), test.placement)
			}
		})
	}
}

func TestNativeOwnerClassifiesAcquiredCodeInsteadOfLiveCheckout(t *testing.T) {
	for _, selectedGo := range []bool{false, true} {
		t.Run(fmt.Sprint(selectedGo), func(t *testing.T) {
			cfg, state := nativeConfigFixture(t)
			root, _ := sourcetest.Repository(t)
			sourcetest.Write(t, filepath.Join(root, ".sparkwing", "go.mod"), "module pipeline\n\ngo 1.26.0\n\nrequire github.com/sparkwing-dev/sparkwing/sparkwing v1.2.3\n")
			sourcetest.Git(t, root, "add", ".")
			sourcetest.Git(t, root, "commit", "-qm", "go pipeline")
			old := sourcetest.Git(t, root, "rev-parse", "HEAD")
			sourcetest.Write(t, filepath.Join(root, ".sparkwing", "package.json"), `{"dependencies":{"@sparkwing/sdk":"1.2.3"}}`)
			sourcetest.Git(t, root, "add", ".")
			sourcetest.Git(t, root, "commit", "-qm", "typescript pipeline")
			request := &state.snapshot.Run.Request.Request
			request.Git = runspec.Git{Repository: runspec.Repository{Key: runspec.RepoKey("local:" + root)}, SHA: sourcetest.Git(t, root, "rev-parse", "HEAD")}
			request.Source.Location = runspec.SourceLocation{LocalCheckout: root, PipelineDir: ".sparkwing"}
			request.Source.Ref = request.Git.SHA
			if selectedGo {
				request.Source.Ref = old
			}
			cfg.Source.Workspace = t.TempDir()
			snapshots, err := NewFileEnvironmentSnapshots(filepath.Join(cfg.Home, "environments"))
			if err != nil {
				t.Fatal(err)
			}
			request.Env, err = snapshots.Capture(t.Context(), sourcetest.Environment(t))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Principal.Capability.Unit = capability.UnitTrigger
			cfg.Principal.Capability.Binding.Kind = capability.BindingTrigger
			cfg.Principal.Capability.Binding.NodeID = ""
			cfg.Refresh = func(context.Context) (capability.Principal, error) { return cfg.Principal, nil }
			cfg.Storage = func(context.Context, capability.Principal) (StorageBinding, error) {
				data := &nativeStorageFixture{}
				return StorageBinding{Bytes: data, Records: data, Authority: blob.Authority{CapabilityRef: cfg.Principal.Capability.Prefix}}, nil
			}
			boundary := errors.New("verified engine resolution boundary")
			resolved := false
			cfg.Source.SDK = engineid.GoSDK
			cfg.Source.Target = releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: "linux", GOARCH: "amd64"}
			cfg.Source.BuildEnvironment = sourcetest.BuildEnvironment
			cfg.Source.Engines = nativeEngine{resolve: func(_ context.Context, pin engineid.Pin, _ releaseasset.Target) (engine.Resolved, error) {
				resolved = true
				sdk, version, manifest := engineid.TypeScriptSDK, "1.2.3", "package.json"
				if selectedGo {
					sdk, version, manifest = engineid.GoSDK, "v1.2.3", "go.mod"
				}
				if pin.SDK != sdk || pin.Version != version || pin.Manifest != manifest || pin.InputsDigest == "" {
					t.Fatalf("owner selected a different SDK pin: %+v", pin)
				}
				return engine.Resolved{}, boundary
			}}
			listener := &processListener{closed: make(chan struct{})}
			services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) { return listener, nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := services.Close(); err != nil {
					t.Error(err)
				}
			})
			spec, err := source.ForRequest(state.snapshot.Run.Request)
			if err != nil {
				t.Fatal(err)
			}
			entry, err := source.Acquire(t.Context(), spec, services.Config.Source)
			if entry != nil || !resolved || !errors.Is(err, boundary) {
				t.Fatalf("local TypeScript owner did not reach its engine: resolved=%t entry=%v error=%v", resolved, entry, err)
			}
			if _, err := os.Stat(filepath.Join(root, ".sparkwing", "package.json")); err != nil {
				t.Fatal("source cleanup removed the local checkout")
			}
		})
	}
}

func TestNativeSDKSelectionDefersUnacceptedClassification(t *testing.T) {
	for _, test := range []struct {
		name, manifest, pipeline string
		accepted                 bool
		want                     engineid.SDKKind
		refused                  bool
	}{
		{name: "go", pipeline: ".sparkwing"},
		{name: "typescript", manifest: `{"devDependencies":{"@sparkwing/sdk":"1.2.3"}}`, pipeline: "pipelines"},
		{name: "malformed", manifest: `{"dependencies":`, pipeline: ".sparkwing", refused: true},
		{name: "escape", pipeline: "../outside", refused: true},
		{name: "accepted", manifest: `{"dependencies":`, pipeline: ".sparkwing", accepted: true, want: engineid.TypeScriptSDK},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg, state := nativeConfigFixture(t)
			root := t.TempDir()
			pipeline := test.pipeline
			if test.refused {
				pipeline = ".sparkwing"
			}
			if err := os.Mkdir(filepath.Join(root, pipeline), 0o700); err != nil {
				t.Fatal(err)
			}
			if test.manifest != "" {
				sourcetest.Write(t, filepath.Join(root, pipeline, "package.json"), test.manifest)
			}
			state.snapshot.Run.Request.Request.Git.Repository.Key = runspec.RepoKey("local:" + root)
			state.snapshot.Run.Request.Request.Source.Location = runspec.SourceLocation{LocalCheckout: root, PipelineDir: test.pipeline}
			if test.accepted {
				state.snapshot.Run.Spec = &runspec.Spec{Resolved: runspec.Resolved{Engine: engineid.Identity{Pin: engineid.Pin{SDK: test.want}}}}
			}
			opened := false
			services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) {
				opened = true
				return &processListener{closed: make(chan struct{})}, nil
			})
			if services.Close != nil {
				t.Cleanup(func() {
					if err := services.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			if err != nil || !opened || services.Config.Source.SDK != test.want {
				t.Fatalf("source SDK=%q, opened=%t error=%v", services.Config.Source.SDK, opened, err)
			}
		})
	}
}

type nativeStorageFixture struct {
	blob.Store
	blob.RecordStore
}

func TestNativeOwnerEvaluationUsesItsOwnBinderBeforeAnyWorkAward(t *testing.T) {
	cfg, _ := nativeConfigFixture(t)
	cfg.Principal.Capability.Unit = capability.UnitTrigger
	cfg.Principal.Capability.Binding.Kind = capability.BindingTrigger
	cfg.Principal.Capability.Binding.NodeID = ""
	cfg.Refresh = func(context.Context) (capability.Principal, error) { return cfg.Principal, nil }
	cfg.Storage = func(context.Context, capability.Principal) (StorageBinding, error) {
		data := &nativeStorageFixture{}
		return StorageBinding{Bytes: data, Records: data, Authority: blob.Authority{CapabilityRef: cfg.Principal.Capability.Prefix}}, nil
	}
	calls := 0
	cfg.Evaluate = func(_ context.Context, input EvaluationInput) (ProcessGrant, error) {
		calls++
		return ProcessGrant{Binding: nodewire.ProcessBinding{RunID: input.Accepted.RunID, JobID: input.NodeID}, Revoke: func() error { return nil }}, nil
	}
	listener := &processListener{closed: make(chan struct{})}
	services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) { return listener, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := services.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, generation := range []int64{0, 1, 19} {
		grant, err := services.Config.Evaluation.Bind(t.Context(), EvaluationInput{Accepted: AcceptedRun{RunID: "run"}, NodeID: "source", Generation: generation})
		if err != nil || grant.Binding.JobID != "source" {
			t.Fatalf("owner evaluation required a node award: %+v %v", grant, err)
		}
		if err := grant.Revoke(); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 {
		t.Fatal("owner evaluation bypassed its binder")
	}
}

func FuzzNativeBindingsRejectForeignScopeBeforeTransport(f *testing.F) {
	f.Add(uint8(1), "foreign", false)
	f.Add(uint8(2), "foreign", true)
	f.Add(uint8(4), "foreign", false)
	f.Fuzz(func(t *testing.T, fields uint8, suffix string, refreshed bool) {
		cfg, state := nativeConfigFixture(t)
		fields = fields%7 + 1
		if refreshed {
			principal := cfg.Principal
			if fields&1 != 0 {
				principal.Authority.ID += "-foreign-" + suffix
			}
			if fields&2 != 0 {
				principal.Capability.Team += "-foreign-" + suffix
			}
			if fields&4 != 0 {
				principal.Capability.Binding.RunID += "-foreign-" + suffix
			}
			cfg.Refresh = func(context.Context) (capability.Principal, error) { return principal, nil }
		} else {
			if fields&1 != 0 {
				state.snapshot.Run.ID += "-foreign-" + suffix
			}
			if fields&2 != 0 {
				state.snapshot.Run.Team += store.Team("-foreign-" + suffix)
			}
			if fields&4 != 0 {
				state.snapshot.Run.Request.Request.Team += "-foreign-" + suffix
			}
		}
		opened := false
		services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) {
			opened = true
			return nil, errors.New("unexpected transport")
		})
		if err == nil || opened || services.Close != nil {
			t.Fatal("foreign state reached process service construction")
		}
	})
}

func TestNativeOwnerEvaluationHasProductionBinder(t *testing.T) {
	cfg, state := nativeConfigFixture(t)
	claims, authority, _, _ := localClaimsFixture(t)
	principal, _ := claims.current(t.Context())
	principal.Class = capability.CredentialBearer
	principal.Capability.Audience = capability.Controller
	principal.Capability.Unit, principal.Capability.UnitID = capability.UnitTrigger, "owner-unit"
	principal.Capability.Purpose, principal.Capability.Issuance = capability.PurposeTrigger, capability.Award
	principal.Capability.Grants = []capability.Grant{capability.DataRead, capability.NodeReport}
	principal.Capability.Digest = sha256.Sum256([]byte("owner-token"))
	authority.snapshot.Authorities[0].Principal = principal
	authority.snapshot.Binding.Current = principal.Capability.Binding
	cfg.Principal, cfg.Parent, cfg.Bindings = principal, authority, authority
	cfg.Refresh = func(context.Context) (capability.Principal, error) { return principal, nil }
	cfg.Storage = func(context.Context, capability.Principal) (StorageBinding, error) {
		data := &nativeStorageFixture{}
		return StorageBinding{Bytes: data, Records: data, Authority: blob.Authority{CapabilityRef: principal.Capability.Prefix}}, nil
	}
	state.node = runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Spec: []byte(`{"id":"job"}`), SpecHash: "source-hash"}
	listener := &processListener{closed: make(chan struct{})}
	services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) { return listener, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := services.Close(); err != nil {
			t.Error(err)
		}
	})
	grant, err := services.Config.Evaluation.Bind(t.Context(), EvaluationInput{Accepted: AcceptedRun{RunID: "run"}, NodeID: "job", SpecHash: "source-hash"})
	if err != nil {
		t.Fatal(err)
	}
	if grant.Binding.JobID != "job" || grant.Binding.Routes.Bearer == "" || grant.Revoke == nil {
		t.Fatalf("incomplete owner process: %+v", grant)
	}
	if err := grant.Revoke(); err != nil {
		t.Fatal(err)
	}
}

func TestNativeServicesNamesRefusedSubmittedVariable(t *testing.T) {
	for _, name := range []string{"APPDATA", "PSModulePath"} {
		t.Run(name, func(t *testing.T) {
			cfg, state := nativeConfigFixture(t)
			const value = "private-submitted-value-3483"
			cfg.Source.Base = procenv.Base{}
			cfg.SubmittedEnv = map[string][]byte{name: []byte(value)}
			var err error
			state.snapshot.Run.Request.Request.Env, err = runspec.EnvironmentDigest(map[string]string{name: value}, strings.Repeat("5", 64))
			if err != nil {
				t.Fatal(err)
			}
			_, err = NewNativeServices(t.Context(), cfg)
			if err == nil {
				t.Fatal("runner accepted refused submitted environment")
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("refusal omits name: %v", err)
			}
			if strings.Contains(err.Error(), value) {
				t.Fatal("refusal exposes value")
			}
			for _, want := range []string{"job environment", "runner host", "run.submit_env_allow"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal lacks repair %q: %v", want, err)
				}
			}
		})
	}
}

func TestOwnerRenewalSendsTheHeartbeatWithoutReadingAuthentication(t *testing.T) {
	cfg, _ := nativeConfigFixture(t)
	owner := capability.Principal{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "owner"}, Capability: capability.Capability{
		Prefix: "owner", Team: "default", Unit: capability.UnitTrigger, Binding: capability.Binding{Kind: capability.BindingTrigger, RunID: "run", Holder: "account", Generation: 1},
	}}
	refreshes, renewals := 0, 0
	cfg.Principal = owner
	cfg.Refresh = func(context.Context) (capability.Principal, error) { refreshes++; return owner, nil }
	cfg.Storage = func(context.Context, capability.Principal) (StorageBinding, error) {
		return StorageBinding{Bytes: executorStorageBytes{}, Records: executorStorageRecords{}, Authority: blob.Authority{CapabilityRef: "owner"}}, nil
	}
	cfg.Renew = func(_ context.Context, prefix string, _ bool) (runstate.LeaseBeat, error) {
		renewals++
		if prefix != "owner" {
			t.Fatalf("renewed %q, want the award's prefix", prefix)
		}
		return runstate.LeaseBeat{}, nil
	}
	services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) { return &processListener{closed: make(chan struct{})}, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := services.Close(); err != nil {
			t.Error(err)
		}
	})
	read := refreshes
	actor := runstate.Actor{Kind: runstate.ActorRunHost, Authority: owner.Authority, CapabilityPrefix: "owner", Owner: runstate.OwnerLeaseRef{Kind: runstate.OwnerTrigger, EvalFence: runspec.EvalFence{RunID: "run", Holder: "account", Generation: 1}}}
	for range 3 {
		if _, err := services.Config.Owner.Renew(t.Context(), actor, false); err != nil {
			t.Fatal(err)
		}
	}
	if renewals != 3 || refreshes != read {
		t.Fatalf("three owner renewals sent %d heartbeats and %d authentication reads, want 3 and none", renewals, refreshes-read)
	}
}
