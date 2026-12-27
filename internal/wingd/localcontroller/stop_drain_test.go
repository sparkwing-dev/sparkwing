//go:build unix

package localcontroller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/runners"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// safety: this covers the stop's own runner wait plus time for two subsecond jobs on a loaded machine.
const stopDrainBound = wingd.LocalRunnerRetireWait + 25*time.Second

// safety: the award fixture has already reconciled and closes its own store; a second call of either fails.
type awardRuntimeController struct{ *localController }

func (awardRuntimeController) Reconcile(context.Context) (wingd.LocalActivity, error) {
	return wingd.LocalActivity{}, nil
}

func (awardRuntimeController) Close() error { return nil }

// safety: jobs are admitted by the running controller, because a stub would hide its refusal while draining.
type stoppingAdmission struct {
	nodehost.Admitter
	admitted func(context.Context) error
}

func (a *stoppingAdmission) Acquire(ctx context.Context, request wingwire.AdmissionRequest, queued func(wingwire.Queued)) (nodehost.Lease, error) {
	lease, err := a.Admitter.Acquire(ctx, request, queued)
	if err != nil {
		return lease, err
	}
	if err := a.admitted(ctx); err != nil {
		return nil, errors.Join(err, lease.Release())
	}
	return lease, nil
}

func activeRunnerClaimant(subject, id string, pid int) localClaimant {
	return func(t *testing.T, b Binding, root capability.Principal) string {
		t.Helper()
		operator := b.Store.AsOperator()
		issued, err := operator.DelegateCapability(t.Context(), capability.DelegateSpec{Parent: root.Authority, Audience: capability.Controller, Grants: []capability.Grant{capability.NodesClaim, capability.TriggersClaim}, Binding: capability.Binding{Kind: capability.BindingNone}})
		if err != nil {
			t.Fatal(err)
		}
		birth, err := procgroup.ProcessBirth(pid)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := operator.RegisterLocalRunner(t.Context(), subject, store.LocalRunnerInstance{ID: id, CapabilityPrefix: issued.Capability.Prefix, PID: pid, ProcessBirth: birth, Version: "v1.2.3", BuildIdentity: "stop-drain-test"}); err != nil {
			t.Fatal(err)
		}
		if err := operator.ActivateLocalRunner(t.Context(), subject, id); err != nil {
			t.Fatal(err)
		}
		return issued.Capability.Prefix
	}
}

type noClaims struct{ t *testing.T }

func (n noClaims) Claim(context.Context, controllerwire.ClaimRequest) (controllerwire.ClaimResponse, error) {
	n.t.Error("a version-denied runner claimed work")
	return controllerwire.ClaimResponse{}, nil
}

func (noClaims) Host(context.Context, controllerwire.ClaimedUnit) error { return nil }

func TestVersionDeniedRunnerStartsNoMoreJobsOfItsHeldRun(t *testing.T) {
	subject, err := wingd.CurrentLocalSubject()
	if err != nil {
		t.Fatal(err)
	}
	const runner = "denied-runner"
	award := openLocalAwardClaimedBy(t, localAwardPlan(), activeRunnerClaimant(subject, runner, os.Getpid()))
	denied, drained := errors.New("runner version is revoked"), errors.New("drain not requested")
	loop := &runners.Loop{
		Config: runners.LoopConfig{Version: "v1.2.3", MaxConcurrent: 1}, Controller: noClaims{t}, Host: noClaims{t},
		CheckVersion:    func(context.Context, string) error { return denied },
		OnClaimsStopped: func() { drained = award.controller.DrainLocalRunner(t.Context(), subject, runner) },
	}
	if err := loop.Run(t.Context()); !errors.Is(err, denied) || drained != nil {
		t.Fatalf("version-denied runner: %v, drain: %v", err, drained)
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(award.admitted.RunID), NodeID: "first"}
	next, err := award.binding.Tenant.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: ref, Actor: award.actor, Policy: runstate.SourceNone})
	if err != nil || next.Kind != runstate.Dispatch || next.Claim != nil {
		t.Fatalf("denied runner's next job = %s, claim %v, %v; want it left for a successor", next.Kind, next.Claim, err)
	}
}

func TestDaemonStopEndsWhileARunIsInProgress(t *testing.T) {
	plan := localAwardPlan()
	for _, tc := range []struct {
		name        string
		jobs        []nodewire.JobSpec
		stopAtClaim bool
	}{
		{name: "every job already admitted", jobs: plan.Jobs[:1]},
		{name: "a claimed job not yet admitted", jobs: plan.Jobs[:1], stopAtClaim: true},
		{name: "a dependent job not yet dispatched", jobs: plan.Jobs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// safety: stop waits for the runner's process to exit, so the runner needs a process of its own.
			process := exec.Command("cat")
			input, err := process.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := process.Start(); err != nil {
				t.Fatal(err)
			}
			exitRunner := sync.OnceFunc(func() {
				if err := errors.Join(input.Close(), process.Wait()); err != nil {
					t.Error(err)
				}
			})
			t.Cleanup(exitRunner)
			subject, err := wingd.CurrentLocalSubject()
			if err != nil {
				t.Fatal(err)
			}
			const runner = "stopping-runner"
			admission := &stoppingAdmission{}
			award := newLocalAwardClaimedBy(t, nodewire.PlanDoc{Jobs: tc.jobs}, admission, activeRunnerClaimant(subject, runner, process.Process.Pid))
			home := award.binding.Home
			admission.Admitter = nodehost.MachineAdmission(home, "v1.2.3").Daemon
			runtime, err := wingd.NewLocalRuntime(wingd.LocalRuntimeConfig{
				// safety: other load on the test machine must not delay the jobs' admission.
				Admission: wingd.Config{Home: home, Budget: userconfig.Budget{IgnoreExternal: true}}, Dashboard: wingd.DashboardSettings{Address: "127.0.0.1:0"},
				Open: func(context.Context, string) (wingd.LocalController, error) {
					return awardRuntimeController{award.controller}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			served, endServing := context.WithCancel(context.Background())
			exited := make(chan error, 1)
			go func() { exited <- runtime.Run(served, wingd.LocalStartOptions{Home: home, Version: "v1.2.3"}) }()
			controllerExited := false
			t.Cleanup(func() {
				endServing()
				if !controllerExited {
					<-exited
				}
			})
			if _, err := runtime.AwaitReady(t.Context()); err != nil {
				t.Fatal(err)
			}

			watch, err := wingclient.NewLocalRunnerClient(home, "v1.2.3")
			if err != nil {
				t.Fatal(err)
			}
			stopped := make(chan error, 1)
			var stop sync.Once
			stopController := func(ctx context.Context) error {
				stop.Do(func() { //nolint:contextcheck // The stop outlives the job whose context this is, so it uses the test's.
					go func() { stopped <- wingclient.Stop(t.Context(), wingclient.Options{Home: home, RetireRunner: true}) }()
				})
				instance, err := watch.Watch(ctx, runner, "active")
				if err == nil && instance.State != "draining" {
					err = fmt.Errorf("stop left the runner %s, want draining", instance.State)
				}
				return err
			}
			admission.admitted = stopController
			award.adoptLikeTheRunner(func(ctx context.Context, _ runstate.ReconciledNode) error {
				if tc.stopAtClaim {
					return stopController(ctx)
				}
				return nil
			})

			running, abandonRun := context.WithTimeout(t.Context(), stopDrainBound)
			defer abandonRun()
			owner := make(chan error, 1)
			go func() {
				_, err := award.run(running, t)
				// safety: a run that ends before its stop would leave the waits below blocked.
				stop.Do(func() { stopped <- errors.New("the run ended before a stop was requested"); endServing() })
				err = errors.Join(err, award.binding.Store.AsOperator().StopLocalRunner(context.WithoutCancel(running), subject, runner))
				if running.Err() == nil {
					exitRunner()
				}
				owner <- err
			}()
			select {
			case err := <-exited:
				controllerExited = true
				if err != nil {
					t.Error("controller exit:", err)
				}
			case <-running.Done():
				snapshot, err := award.binding.Tenant.ReadSnapshot(context.WithoutCancel(running), award.admitted.RunID)
				if err != nil {
					t.Error(err)
				}
				for _, node := range snapshot.Nodes {
					t.Logf("job %s: status=%s outcome=%q claimed_by=%q ready=%t", node.Ref.NodeID, node.Status, node.Outcome, node.ClaimedBy, node.ReadyAt != nil)
				}
				t.Errorf("daemon stop left the controller stopping for %s: its runner still holds the run", stopDrainBound)
			}
			if err := <-owner; err != nil && controllerExited {
				t.Error("run owner:", err)
			}
			if controllerExited {
				snapshot, err := award.binding.Tenant.ReadSnapshot(t.Context(), award.admitted.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if snapshot.Run.State != runstate.RunSuccess || len(snapshot.Nodes) != len(tc.jobs) {
					t.Errorf("held run ended %s with %d jobs, want %s with %d", snapshot.Run.State, len(snapshot.Nodes), runstate.RunSuccess, len(tc.jobs))
				}
				for _, node := range snapshot.Nodes {
					if node.Status != runstate.StatusDone || node.Outcome != runstate.NodeSuccess {
						t.Errorf("job %s ended status=%s outcome=%q, want done and successful", node.Ref.NodeID, node.Status, node.Outcome)
					}
				}
			}
			returning, giveUp := context.WithTimeout(t.Context(), stopDrainBound)
			defer giveUp()
			select {
			case err := <-stopped:
				// safety: a stop that outlasts its own wait reports held work and finishes in the background.
				var held *apierr.Error
				if err != nil && (!errors.As(err, &held) || held.Code != hosterr.Unavailable) {
					t.Error("daemon stop:", err)
				}
			case <-returning.Done():
				t.Errorf("daemon stop did not return within %s of the controller's exit", stopDrainBound)
			}
		})
	}
}
