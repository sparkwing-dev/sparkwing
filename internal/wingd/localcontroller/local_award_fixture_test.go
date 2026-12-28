//go:build unix

package localcontroller

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// safety: this owns a run through the production award wiring (controller HTTP API, private host client, remote
// host store and native services), so cancellation tests exercise real authorization rather than stubs.
type localAward struct {
	binding    Binding
	controller *localController
	admitted   store.AdmissionResult
	private    *client.LocalHostClient
	state      *nodehost.RemoteHostStore
	services   nodehost.NativeServices
	actor      runstate.Actor
	principal  capability.Principal
	selected   engine.Resolved
	executable string
	plan       []byte
	arguments  []string
	db         *sql.DB
	options    client.EngineOptions
}

func (a *localAward) expireClaim(ctx context.Context, t *testing.T, node string) []store.ReapedUnit {
	t.Helper()
	if _, err := a.db.ExecContext(ctx, "UPDATE nodes SET lease_expires_at="+strconv.FormatInt(time.Now().UnixNano(), 10)+" WHERE run_id='"+a.admitted.RunID+"' AND node_id='"+node+"'"); err != nil {
		t.Fatal(err)
	}
	reaped, err := a.binding.Store.AsOperator().ReapUnits(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	return reaped
}

func newLocalAward(t *testing.T, plan nodewire.PlanDoc, admission nodehost.Admitter, wrap ...func(http.Handler) http.Handler) *localAward {
	t.Helper()
	return newLocalAwardClaimedBy(t, plan, admission, peerRootClaimant, wrap...)
}

type localClaimant func(*testing.T, Binding, capability.Principal) string

func peerRootClaimant(_ *testing.T, _ Binding, root capability.Principal) string {
	return root.Capability.Prefix
}

func newLocalAwardClaimedBy(t *testing.T, plan nodewire.PlanDoc, admission nodehost.Admitter, claimant localClaimant, wrap ...func(http.Handler) http.Handler) *localAward {
	t.Helper()
	a := openLocalAwardClaimedBy(t, plan, claimant, wrap...)
	b := a.binding
	var err error
	a.services, err = nodehost.NewNativeServices(t.Context(), nodehost.WithClient(nodehost.NativeConfig{Home: b.Home, Admission: nodehost.ComposeStartGate(a.state, &nodehost.LocalAdmission{Daemon: admission}, true), Local: func(runstate.NodeRow) bool { return true }, Store: a.state, Parent: a.private, Bindings: a.private, Principal: a.principal, Refresh: a.private.Principal, Renew: b.Store.AsOperator().RenewUnit, Source: source.Options{Engines: pipelineEngine{a.selected}, Base: procenv.Base{Local: true}}, LocalController: true}, a.private))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.services.Close(); err != nil {
			t.Error(err)
		}
	})
	return a
}

// safety: this stops short of the native services, whose process listener keeps a fake clock from advancing.
func openLocalAward(t *testing.T, plan nodewire.PlanDoc, wrap ...func(http.Handler) http.Handler) *localAward {
	t.Helper()
	return openLocalAwardClaimedBy(t, plan, peerRootClaimant, wrap...)
}

func openLocalAwardClaimedBy(t *testing.T, plan nodewire.PlanDoc, claimedBy localClaimant, wrap ...func(http.Handler) http.Handler) *localAward {
	t.Helper()
	ctx := t.Context()
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	a := &localAward{}
	var claimant *ClaimProfile
	c, db := openAwardFixture(t, func(ctx context.Context, binding Binding) (Services, error) {
		a.binding = binding
		services := serviceFixture(binding)
		var err error
		claimant, err = NewClaimProfile(nil)
		if err != nil {
			t.Fatal(err)
		}
		objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: t.TempDir(), Endpoint: "http://controller", SigningKey: make([]byte, 32)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := objects.Close(); err != nil {
				t.Error(err)
			}
		})
		server := controller.New(binding.Store, nil).WithEngineController(binding.Controller).WithDataObjects(objects)
		services.HTTP = server.HTTP()
		services.Policies = server.StorePolicies()
		services.Policies.ClaimProfiles = claimant
		state, err := NewState(binding)
		services.State = state
		return services, err
	})
	if _, err := c.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if db == nil {
		db = stateSQL(t, a.binding)
	}
	a.db = db
	b := a.binding
	a.controller = c
	peer, err := b.Store.AsOperator().ReadAuthentication(ctx, capability.CredentialLookup{Class: capability.CredentialPeer, Peer: capability.Subject{Kind: capability.SubjectLocal, ID: claimant.subject}}, capability.RequestEvidence{})
	if err != nil {
		t.Fatal(err)
	}
	snapshots, err := nodehost.NewFileEnvironmentSnapshots(filepath.Join(b.Home, "environments"))
	if err != nil {
		t.Fatal(err)
	}
	environment, err := snapshots.Capture(ctx, []string{"PATH=" + os.Getenv("PATH")})
	if err != nil {
		t.Fatal(err)
	}
	request := runspec.Request{Version: 1, Team: string(store.DefaultTeam), Pipeline: "awards", Mode: runspec.IntakeExecute, Origin: runspec.OriginLocal, Dispatch: runspec.DispatchHost, Env: environment, EnvironmentSource: runspec.EnvironmentCaptured, Git: runspec.Git{Repository: runspec.Repository{Key: "git:example.com/repo"}, SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, Source: runspec.Source{Ref: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Location: runspec.SourceLocation{LocalCheckout: t.TempDir(), PipelineDir: "."}}}
	a.admitted, err = b.Tenant.AdmitRun(ctx, store.IntakeRequest{Authority: peer.Authorities[0].Principal.Authority, Request: request})
	if err != nil {
		t.Fatal(err)
	}
	root := peer.Authorities[0].Principal
	award, err := b.Store.AsOperator().ClaimUnit(ctx, store.UnitDemand{CapabilityPrefix: claimedBy(t, b, root), Target: &store.UnitRef{Kind: capability.UnitTrigger, RunID: runspec.RunID(a.admitted.RunID)}})
	if err != nil {
		t.Fatal(err)
	}
	a.principal, err = b.Store.AsOperator().LookupCapability(ctx, sha256.Sum256(award.Bearer))
	if err != nil {
		t.Fatal(err)
	}
	api := c.HTTP().API
	for _, around := range wrap {
		api = around(api)
	}
	calls := pipelineHTTP(t, api)
	transfers := *calls
	transfers.Timeout = wingdclient.RequestTimeout
	a.options = client.EngineOptions{URL: "http://controller", HTTP: &transfers, Calls: calls, CallBound: limits.DefaultLease, Bearer: func(context.Context) (string, error) { return string(award.Bearer), nil }}
	a.private, err = client.NewLocalHostClient(a.options, a.admitted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.private.Close(); err != nil {
			t.Error(err)
		}
	})
	remote, err := client.NewEngineClient(a.options)
	if err != nil {
		t.Fatal(err)
	}
	a.state, err = nodehost.NewRemoteHostStore(remote, a.private, a.principal.Capability.UnitID, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	a.state.Finish = a.private.FinishRunAndUnit
	a.actor = runstate.Actor{Kind: runstate.ActorRunHost, Authority: a.principal.Authority, CapabilityPrefix: a.principal.Capability.Prefix, Owner: award.Owner}
	declarations := runspec.CheckoutDeclarations{Version: runspec.CheckoutDeclarationsVersion}
	resolved, err := settings.ResolvePlan(settings.PlanInputs{Request: a.admitted.Request, Declarations: declarations, Plan: plan, Context: settings.Context{Local: true}})
	if err != nil {
		t.Fatal(err)
	}
	a.executable, err = os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a.selected = engine.Resolved{Identity: engineid.Identity{Version: "v1.2.3", ManifestDigest: "verified", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.2.3"}}, Executable: a.executable, Target: releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}}
	a.plan, err = json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Tenant.AcceptPlan(ctx, store.PlanAcceptance{RunID: a.admitted.RunID, Actor: a.actor, Seal: runspec.SealInput{Request: a.admitted.Request, Declarations: declarations, Plan: a.plan, Resolved: runspec.Resolved{Engine: a.selected.Identity, Env: environment, Args: map[string]string{}, SecretArgs: []string{}, Settings: resolved, Guards: runspec.Guards{Passed: true}}}})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *localAward) run(ctx context.Context, t *testing.T) (nodehost.RunCompletion, error) {
	t.Helper()
	host, _, _, err := nodehost.NewNativeHost(a.services.Config)
	if err != nil {
		return nodehost.RunCompletion{}, err
	}
	host.Acquire = func(context.Context, nodehost.RunInput) (*source.Entry, error) {
		return &source.Entry{Engine: a.selected, Directory: t.TempDir(), Command: append([]string{a.executable, "-test.run=^TestLocalAwardProcess$", "--", "local-award-process", string(a.plan)}, a.arguments...)}, nil
	}
	requestBody, err := json.Marshal(a.admitted.Request.Request)
	if err != nil {
		return nodehost.RunCompletion{}, err
	}
	return host.Run(ctx, nodehost.RunInput{RunID: a.admitted.RunID, Owner: a.actor, RequestHash: string(a.admitted.Request.Hash), SealedRequest: requestBody, Storage: a.services.Storage, GrantedRunner: nodewire.RunnerIdentity{Name: a.principal.Capability.Subject.ID, Type: "coordinator", Labels: []string{}}})
}

// safety: adoption mirrors the runner's native hosting, where the private client retains the node's reporting
// bearer before the services authorize execution.
func (a *localAward) adoptLikeTheRunner(before func(context.Context, runstate.ReconciledNode) error) {
	adopt := a.services.Config.Owner.AdoptClaim
	a.services.Config.Owner.AdoptClaim = func(ctx context.Context, claim runstate.ReconciledNode) error {
		if err := a.private.AdoptClaim(ctx, claim); err != nil {
			return err
		}
		if before != nil {
			if err := before(ctx, claim); err != nil {
				return err
			}
		}
		return adopt(ctx, claim)
	}
}
