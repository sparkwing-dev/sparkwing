//go:build unix

package wingd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/sessionledger"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type cleanupRunRegistry struct {
	FuncRunStore
	LocalRunnerStore
}

type cleanupRegistryAdapter struct{ *store.Operator }

func cleanupWireInstance(i store.LocalRunnerInstance) localhostwire.LocalRunnerInstance {
	return localhostwire.LocalRunnerInstance{ID: i.ID, CapabilityPrefix: i.CapabilityPrefix, Machine: i.Machine, PID: i.PID, ProcessBirth: i.ProcessBirth, Version: i.Version, BuildIdentity: i.BuildIdentity, State: i.State}
}

// safety: like the controller adapter, report a missing runner as apierr.NotFound, which retirement reads as stopped.
func cleanupRegistryError(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return &apierr.Error{Code: apierr.NotFound, Message: err.Error()}
	}
	return err
}

func (r cleanupRegistryAdapter) ActiveLocalRunner(ctx context.Context, subject string) (localhostwire.LocalRunnerInstance, error) {
	i, err := r.Operator.ActiveLocalRunner(ctx, subject)
	return cleanupWireInstance(i), cleanupRegistryError(err)
}

func (r cleanupRegistryAdapter) ReadLocalRunner(ctx context.Context, subject, id string) (localhostwire.LocalRunnerInstance, error) {
	i, err := r.Operator.ReadLocalRunner(ctx, subject, id)
	return cleanupWireInstance(i), cleanupRegistryError(err)
}

func (r cleanupRegistryAdapter) RegisterLocalRunner(ctx context.Context, subject string, i localhostwire.LocalRunnerInstance) (localhostwire.LocalRunnerInstance, error) {
	result, err := r.Operator.RegisterLocalRunner(ctx, subject, store.LocalRunnerInstance{ID: i.ID, CapabilityPrefix: i.CapabilityPrefix, PID: i.PID, ProcessBirth: i.ProcessBirth, Version: i.Version, BuildIdentity: i.BuildIdentity})
	return cleanupWireInstance(result), err
}

func TestControllerStopRetryAfterRunnerCredentialCleanup(t *testing.T) {
	for _, name := range []string{"credential-live", "credential-revoked", "retry-after-self-stop"} {
		revoke, selfStop := name == "credential-revoked", name == "retry-after-self-stop"
		t.Run(name, func(t *testing.T) {
			s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			}()
			subject, err := CurrentLocalSubject()
			if err != nil {
				t.Fatal(err)
			}
			op := s.AsOperator()
			auth, err := op.ReadAuthentication(t.Context(), capability.CredentialLookup{Class: capability.CredentialPeer, Peer: capability.Subject{Kind: capability.SubjectLocal, ID: subject}}, capability.RequestEvidence{})
			if err != nil {
				t.Fatal(err)
			}
			root := auth.Authorities[0].Principal.Authority
			child, err := op.DelegateCapability(t.Context(), capability.DelegateSpec{Parent: root, Audience: capability.Controller, Grants: []capability.Grant{capability.NodesClaim, capability.TriggersClaim}, Binding: capability.Binding{Kind: capability.BindingNone}})
			if err != nil {
				t.Fatal(err)
			}
			process := exec.Command("/bin/sleep", "60")
			if err := process.Start(); err != nil {
				t.Fatal(err)
			}
			joined := false
			defer func() {
				if !joined {
					_ = process.Process.Kill()
					_ = process.Wait()
				}
			}()
			birth, err := admissionProcessBirth(process.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			instance, err := op.RegisterLocalRunner(t.Context(), subject, store.LocalRunnerInstance{ID: "cleanup-runner", CapabilityPrefix: child.Capability.Prefix, PID: process.Process.Pid, ProcessBirth: birth, Version: "test", BuildIdentity: "test"})
			if err != nil {
				t.Fatal(err)
			}
			if err := op.ActivateLocalRunner(t.Context(), subject, instance.ID); err != nil {
				t.Fatal(err)
			}
			firstRequest := controllerHTTPRequest(t, http.MethodPost, "drain?runner=retire", "", true)
			firstCtx, cancel := context.WithCancel(firstRequest.Context())
			defer cancel()
			registry := &cleanupRunRegistry{LocalRunnerStore: cleanupRegistryAdapter{op}}
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			d.cfg.Runs = registry
			handler := d.controllerHTTP(http.NotFoundHandler())
			first := httptest.NewRecorder()
			started := time.Now()
			handler.ServeHTTP(first, firstRequest.WithContext(firstCtx))
			if first.Code != http.StatusServiceUnavailable {
				t.Fatalf("first stop=%d %s", first.Code, first.Body)
			}
			if body := first.Body.String(); !strings.Contains(body, "is still finishing held work; the local controller stops on its own once that runner exits") || !strings.Contains(body, "sparkwing daemon status") {
				t.Fatalf("first stop did not explain the background stop: %s", body)
			}
			t.Logf("retirement timeout returned in %s: %s", time.Since(started), first.Body)
			state, err := op.ReadLocalRunner(t.Context(), subject, instance.ID)
			if err != nil || state.State != "draining" {
				t.Fatalf("drain was not persisted: %+v %v", state, err)
			}
			select {
			case <-d.quit:
				t.Fatal("first stop closed controller")
			default:
			}
			// safety: normal cleanup ends credential authority before this process disappears.
			if err := op.StopLocalRunner(t.Context(), subject, instance.ID); err != nil {
				t.Fatal(err)
			}
			if revoke {
				tenant, err := s.ForTeam(t.Context(), store.DefaultTeam)
				if err != nil {
					t.Fatal(err)
				}
				ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: instance.CapabilityPrefix}
				if err := tenant.RevokeAuthority(t.Context(), runstate.Actor{Authority: root}, ref); err != nil {
					t.Fatal(err)
				}
			}
			if revoke {
				live := httptest.NewRecorder()
				handler.ServeHTTP(live, controllerHTTPRequest(t, http.MethodPost, "drain?runner=retire", "", true))
				if live.Code != http.StatusInternalServerError || !strings.Contains(live.Body.String(), "authority has ended") {
					t.Fatalf("live revoked runner was not refused: %d %s", live.Code, live.Body)
				}
				select {
				case <-d.quit:
					t.Fatal("live revoked runner lost its controller")
				default:
				}
			}
			if err := process.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = process.Wait()
			joined = true
			alive, err := LocalRunnerProcessAlive(cleanupWireInstance(instance))
			if err != nil || alive {
				t.Fatalf("fixture process remains: alive=%v err=%v", alive, err)
			}
			t.Logf("first stop persisted draining, runner cleanup complete, PID %d absent, revoke=%v", instance.PID, revoke)
			if selfStop {
				wait, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				select {
				case <-d.quit:
				case <-wait.Done():
					t.Fatal("controller stayed open after its held runner exited without another stop")
				}
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, controllerHTTPRequest(t, http.MethodPost, "drain?runner=retire", "", true))
			t.Logf("stop after joined exit: status=%d body=%s", response.Code, response.Body)
			if response.Code != http.StatusOK {
				t.Errorf("stop retry failed after runner exited: %d %s", response.Code, response.Body)
			}

			select {
			case <-d.quit:
			default:
				t.Error("controller remained open after confirmed runner exit")
			}
		})
	}
}

func TestForcedStopNamesTheRecordWhoseSessionIdentityIsInvalid(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	t.Cleanup(func() { d.shutdownWithReason("fixture cleanup") })
	d.runnerHost = crontimer.Host{GOOS: "darwin", SparkwingHome: d.layout.home}
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	instance := localhostwire.LocalRunnerInstance{ID: "runner", State: "active", PID: exited.Process.Pid, ProcessBirth: "exited"}
	d.cfg.Runs = &runnerHTTPFixture{instance: instance}
	dir := paths.PathsAt(d.layout.home).SessionLedgerDir()
	ledger := sessionledger.Open(dir)
	if _, err := ledger.Record(sessionledger.Record{
		Run: "run", Node: "job", OwnerPID: instance.PID, OwnerBirth: instance.ProcessBirth,
		Handle: sessionledger.Handle{Kind: "session", LeaderPID: 4242, SessionID: 4243, LeaderBirth: "birth"},
	}); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))

	damaged := filepath.Join(dir, "run", "job", fmt.Sprintf("%d-4242.json", instance.PID))
	want := damaged + ": invalid guarded session identity: leader pid 4242, session id 4243, a birth token; repair that path, or clean up what it tracks and delete it; to finish, retry sparkwing daemon stop --force"
	if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), want) {
		t.Errorf("forced stop = %d %s, want %q", w.Code, w.Body, want)
	}
}
