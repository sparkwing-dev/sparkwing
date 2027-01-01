package nodehost

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/otelutil"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/storage/logseg"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// NativeServices supplies the per-award host services and their joined cleanup.
type NativeServices struct {
	Config  NativeHostConfig
	Storage StorageBinding
	Close   func() error
}

// NativeConfig binds one authenticated award to shared state and authority services.
type NativeConfig struct {
	SubmittedEnv   map[string][]byte
	SubmitAccept   procenv.SubmitAccept
	Local          func(runstate.NodeRow) bool
	Home           string
	Admission      StartGate
	Store          NativeHostStore
	Parent         capability.AuthenticationReader
	Bindings       capability.BindingChecker
	Principal      capability.Principal
	Refresh        func(context.Context) (capability.Principal, error)
	Renew          func(context.Context, string, bool) (runstate.LeaseBeat, error)
	Source         source.Options
	Services       func(context.Context, capability.Principal, nodewire.JobSpec) (ProcessServices, error)
	Storage        func(context.Context, capability.Principal) (StorageBinding, error)
	Logs           func(context.Context, capability.Principal, blob.LogSubject) (logseg.Uploader, error)
	Evaluate       func(context.Context, EvaluationInput) (ProcessGrant, error)
	ExpansionActor func(context.Context, RunInput, runstate.NodeRow) (runstate.Actor, error)
	ReadFailure    func(context.Context, runspec.NodeRef, int64) (*nodewire.JobFailure, error)
	// WaitSnapshot holds an owner's snapshot read at the controller until the run's
	// version differs from after; nil paces owner waits by polling the store instead.
	WaitSnapshot func(ctx context.Context, run, after string) (snapshot store.RunSnapshot, version string, modified bool, err error)
	// LocalController identifies hosts bound to the private local-controller socket.
	LocalController bool
}

// NewNativeServices constructs the shared host services without opening a state store.
func NewNativeServices(ctx context.Context, cfg NativeConfig) (NativeServices, error) {
	return nativeServices(ctx, cfg, net.Listen)
}

func nativeServices(ctx context.Context, cfg NativeConfig, listen func(string, string) (net.Listener, error)) (_ NativeServices, err error) {
	if cfg.Store == nil || cfg.Parent == nil || cfg.Bindings == nil || cfg.Refresh == nil || cfg.Renew == nil || cfg.Principal.Capability.Team == "" || cfg.Principal.Capability.Binding.RunID == "" {
		return NativeServices{}, errors.New("local native host requires authenticated state, authority, renewal and run bindings")
	}
	home, sourceOptions := cfg.Home, cfg.Source
	current := func(ctx context.Context) (capability.Principal, error) {
		principal, err := cfg.Refresh(ctx)
		if err == nil && (principal.Authority != cfg.Principal.Authority || principal.Capability.Team != cfg.Principal.Capability.Team || principal.Capability.Binding.RunID != cfg.Principal.Capability.Binding.RunID) {
			err = errors.New("local host authority changed")
		}
		return principal, err
	}
	if _, err := current(ctx); err != nil {
		return NativeServices{}, err
	}
	if cfg.Principal.Capability.Unit == capability.UnitTrigger && cfg.Local == nil {
		return NativeServices{}, &apierr.Error{Code: hosterr.PolicyMissing, Message: "owner hosting requires canonical placement eligibility"}
	}
	if cfg.Services == nil || cfg.Storage == nil || cfg.Logs == nil {
		return NativeServices{}, errors.New("local native host requires process services, byte/record storage and shared log publication")
	}
	var storage StorageBinding
	if cfg.Principal.Capability.Unit != capability.UnitNode {
		storage, err = cfg.Storage(ctx, cfg.Principal)
		if err != nil {
			return NativeServices{}, err
		}
		if storage.Bytes == nil || storage.Records == nil || storage.Authority.CapabilityRef != cfg.Principal.Capability.Prefix {
			return NativeServices{}, errors.New("local native host storage is incomplete or belongs to another award")
		}
	}
	snapshots, err := NewFileEnvironmentSnapshots(filepath.Join(home, "environments"))
	if err != nil {
		return NativeServices{}, err
	}
	run, err := cfg.Store.ReadSnapshot(ctx, cfg.Principal.Capability.Binding.RunID)
	if err != nil {
		return NativeServices{}, err
	}
	if run.Run.ID != cfg.Principal.Capability.Binding.RunID || string(run.Run.Team) != cfg.Principal.Capability.Team || run.Run.Request.Request.Team != cfg.Principal.Capability.Team {
		return NativeServices{}, nodeClaimMismatch()
	}
	var captured []string
	if sourceOptions.Base.Local {
		captured, err = snapshots.Load(ctx, run.Run.Request.Request.Env)
		if err != nil {
			return NativeServices{}, err
		}
	}
	masker := sourceOptions.Base.Masker
	if masker == nil {
		masker = secrets.NewMasker()
	}
	sourceOptions.Base.Captured, sourceOptions.Base.Masker = captured, masker
	if !sourceOptions.Base.Local {
		sourceOptions.Base.Ambient = withoutLocalSecrets(sourceOptions.Base.Ambient, run.Run.Request.Request.LocalSecretNames, masker)
		if len(run.Run.Request.Request.Env.Names) > 0 || len(cfg.SubmittedEnv) > 0 {
			if err := runspec.VerifyEnvironment(run.Run.Request.Request.Env, cfg.SubmittedEnv); err != nil {
				return NativeServices{}, err
			}
		}
		sourceOptions.Base, err = procenv.WithSubmitted(sourceOptions.Base, cfg.SubmittedEnv, cfg.SubmitAccept)
		if err != nil {
			return NativeServices{}, err
		}
	}
	if run.Run.Spec != nil {
		sourceOptions.SDK = run.Run.Spec.Resolved.Engine.Pin.SDK
	} else {
		sourceOptions.SDK = ""
	}
	authorities, err := NewProcessAuthorities(ProcessAuthorityDependencies{Parent: cfg.Parent, Bindings: cfg.Bindings})
	if err != nil {
		return NativeServices{}, err
	}
	closeResources := authorities.Close
	defer func() {
		if err != nil {
			err = errors.Join(err, closeResources())
		}
	}()
	temporaryRoot := filepath.Join(home, "tmp")
	if err := fssecure.EnsureDir(temporaryRoot); err != nil {
		return NativeServices{}, err
	}
	temporary, err := fssecure.MkdirPrivateTemp(temporaryRoot, "execution-")
	if err != nil {
		return NativeServices{}, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(temporary))
		}
	}()
	sourceOptions.Base.TempDir = temporary
	claims := &nodeClaims{auth: capability.NewAuthenticator(cfg.Parent), bindings: cfg.Bindings, masker: masker, current: current, readNode: cfg.Store.ReadNode, services: cfg.Services}
	masks := NewMaskRegistry(masker)
	router := routepolicy.New(routepolicy.Authorization{Authenticator: capability.NewAuthenticator(authorities), Bindings: authorities})
	listener, err := listen("tcp", "127.0.0.1:0")
	if err != nil {
		return NativeServices{}, err
	}
	serve, closeHTTP := localProcessHTTP(ctx, listener, router, authorities.Close)
	logs := &localLogs{diagnosticReady: make(chan struct{}), principal: cfg.Principal, upload: cfg.Logs, masker: masker, run: run.Run.ID}
	if cfg.Principal.Capability.Unit == capability.UnitNode {
		logs.diagnosticNode = cfg.Principal.Capability.Binding.NodeID
	}
	if cfg.Principal.Capability.Unit != capability.UnitNode {
		logs.bind(cfg.Principal, 0)
	}
	diagnostics := lease.NewDiagnostics(ctx, func(delivery context.Context, event lease.Event) error {
		select {
		case <-delivery.Done():
			return delivery.Err()
		case <-logs.diagnosticReady:
		}
		return logs.writeKeeper(delivery, event)
	})
	logs.diagnostics = diagnostics
	requestTimings := newRequestDiagnostics(ctx)
	closeResources = func() error {
		requestTimings.close()
		logs.finish(ctx, "")
		// State transitions already committed. Keep bearer transports alive for the bounded tail.
		logs.flushes.Wait()
		diagnostics.Close()
		return closeHTTP()
	}
	processes := &NativeProcesses{Authorities: authorities, Masks: masks, URL: "http://" + listener.Addr().String()}
	claims.processes = processes
	processes.Log = logs.write
	processes.Timing = func(run, node string) func(otelutil.OperationTiming) {
		return requestTimings.observer(logs.requestTimingWriter(run, node))
	}
	delegate := func(ctx context.Context, node string, generation, attempt int64) (ProcessGrant, error) {
		grant, err := claims.delegate(ctx, node, generation, attempt)
		if err == nil {
			serve()
		}
		return grant, err
	}

	outputs := OutputRecords{Bind: func(_ context.Context, input NodeInput) (JobUpload, error) {
		authority := input.Storage.Authority
		if !authority.Upload.Set {
			return JobUpload{}, errors.New("job output requires authenticated upload identity")
		}
		return JobUpload{Identity: authority.Upload.Value, Authority: authority, Key: blob.ResultRecordKey(authority.Attempt.Value, authority.Repo, authority.Ref.Scope, run.Run.Pipeline, blob.KindOutput)}, nil
	}}
	artifacts := ArtifactRecords{Bind: func(ctx context.Context, input NodeInput) (JobUpload, error) {
		upload, err := outputs.Bind(ctx, input)
		upload.Key.Kind = blob.KindManifest
		return upload, err
	}, Producer: func(ctx context.Context, input NodeInput, producer string) (blob.RecordKey, error) {
		row, err := cfg.Store.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(producer)})
		if err != nil {
			return blob.RecordKey{}, err
		}
		if row.Status != runstate.StatusDone || row.ManifestRecord == nil {
			return blob.RecordKey{}, blob.ErrNotFound
		}
		return *row.ManifestRecord, nil
	}}
	caches := DepcacheRecords{Bind: func(ctx context.Context, input NodeInput, key blob.DepcacheKey) (JobUpload, error) {
		upload, err := outputs.Bind(ctx, input)
		upload.Key.Kind, upload.Key.Name, upload.Key.Scope.Key = blob.KindDepcache, key.Name, key.Key
		return upload, err
	}, Resolve: func(ctx context.Context, input NodeInput, cache nodewire.CacheSpec) (string, error) {
		return processes.Session.Environments.cacheDirectory(ctx, input, cache)
	}}
	follower := stateFollower{Store: cfg.Store, Subscribe: localStateSubscription, Hold: cfg.WaitSnapshot, noProgressWarning: new(sync.Once)}
	debug := storeDebugBoundary{store: cfg.Store, follower: follower}
	cfg.Admission.billing = nil
	if cfg.LocalController {
		cfg.Admission.billing = func(_ context.Context, input NodeInput) *capability.BillingProvenance {
			return claims.awardBilling(cfg.Principal, input)
		}
	}
	config := NativeHostConfig{
		Store: logHostStore{NativeHostStore: cfg.Store, logs: logs, unit: cfg.Principal.Capability.Unit}, Lease: lease.Keeper{Diagnostics: diagnostics, Lease: limits.DefaultLease, Interval: limits.Renew(limits.DefaultLease), Attempt: limits.DefaultLease / 4},
		Source: sourceOptions, Snapshots: snapshots, Masks: masks, Processes: processes, Router: router,
		Validation: nodeproto.ValidationContext{Placement: store.RequestPlacement(run.Run.Request.Request)},
		Admission:  cfg.Admission,
		Owner:      OwnerOperations{Renew: localOwnerRenew(cfg.Principal, cfg.Renew), Local: cfg.Local, Debug: debug, Wait: follower.wait, AdoptClaim: claims.adopt, ExpansionActor: cfg.ExpansionActor},
		PlanningLog: func(ctx context.Context, frame nodewire.FrameLog) error {
			return processes.Log(ctx, run.Run.ID, "", frame)
		},
		Executor: ExecutionOperations{ReadFailure: cfg.ReadFailure, PublishOutput: outputs.PublishOutput, Annotate: claims.annotate, PrepareArtifacts: artifacts.Prepare, PrepareCaches: caches.Prepare, BindStorage: func(ctx context.Context, input NodeInput) (StorageBinding, error) {
			principal, err := claims.principal(ctx, input.NodeID, int64(input.Generation), int64(input.Attempt))
			if err != nil {
				return StorageBinding{}, err
			}
			logs.bind(principal, int64(input.Attempt))
			return cfg.Storage(ctx, principal)
		}, Bind: func(ctx context.Context, input NodeInput) (ProcessGrant, error) {
			return delegate(ctx, input.NodeID, int64(input.Generation), int64(input.Attempt))
		}},
		Evaluation: EvaluationOperations{
			Bind: func(ctx context.Context, input EvaluationInput) (ProcessGrant, error) {
				if input.Accepted.RunID != run.Run.ID || input.NodeID == "" || input.Generation < 0 {
					return ProcessGrant{}, nodeClaimMismatch()
				}
				if _, err := current(ctx); err != nil {
					return ProcessGrant{}, err
				}
				evaluate := cfg.Evaluate
				if evaluate == nil {
					evaluate = claims.evaluate
				}
				grant, err := evaluate(ctx, input)
				if err == nil {
					serve()
				}
				return grant, err
			},
		},
	}
	return NativeServices{Config: config, Storage: storage, Close: func() error { return errors.Join(closeResources(), os.RemoveAll(temporary)) }}, nil
}

func localProcessHTTP(ctx context.Context, listener net.Listener, handler http.Handler, release func() error) (func(), func() error) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	var startOnce, closeOnce sync.Once
	var closeErr error
	start := func() {
		startOnce.Do(func() {
			go func() { done <- wingd.ServeLocalHTTP(ctx, listener, observeProcessRequests(handler), nil, nil) }()
		})
	}
	return start, func() error {
		closeOnce.Do(func() {
			cancel()
			start()
			closeErr = errors.Join(<-done, release())
		})
		return closeErr
	}
}

// perf: local workers wake the scheduler through its completion channel, so these wakes only pace changes committed
// by other processes. Each wait subscribes afresh: the first wake after a change stays fast while an idle wait backs
// off to the cap.
const stateFollowFirst, stateFollowMax = 250 * time.Millisecond, 500 * time.Millisecond

func localStateSubscription(ctx context.Context, _ string) (stateSubscription, error) {
	ctx, cancel := context.WithCancel(ctx)
	changed, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		delay := stateFollowFirst
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				select {
				case changed <- struct{}{}:
				default:
				}
				delay = min(2*delay, stateFollowMax)
				timer.Reset(delay)
			}
		}
	}()
	return stateSubscription{Changed: changed, Close: func() error { cancel(); <-done; return nil }}, nil
}

// safety: a remote base inherits the hosting process's tool environment, which
// can still hold values the run releases only through its local secret registry.
func withoutLocalSecrets(environment, names []string, masker *secrets.Masker) []string {
	held := map[string]bool{}
	for _, name := range names {
		held[procenv.NameKey(name, runtime.GOOS)] = true
	}
	kept := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, value, _ := strings.Cut(entry, "=")
		if held[procenv.NameKey(name, runtime.GOOS)] {
			masker.Register(value)
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}
