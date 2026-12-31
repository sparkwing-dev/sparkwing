//go:build unix

package nodehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"

	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type cancelProcessSampler struct{}

func (cancelProcessSampler) Sample() (wingd.HostStat, error) {
	return wingd.HostStat{TotalCores: 2, TotalMemoryBytes: 8 << 30}, nil
}

func cancelMachineLease(ctx context.Context, home, runID string) (bool, error) {
	socket, err := wingd.EnsureSocketPath(home)
	if err != nil {
		return false, err
	}
	body, err := json.Marshal(wingwire.CancelLease{RunID: runID})
	if err != nil {
		return false, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, wingdclient.APIBaseURL+"/api/v1/local/admission/cancel", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	request.Header.Set("Content-Type", "application/json")
	client := wingdclient.NewAPIClient(wingd.APISocketBeside(socket))
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("cancel lease: HTTP %d", response.StatusCode)
	}
	var ack wingwire.CancelLeaseAck
	err = json.NewDecoder(response.Body).Decode(&ack)
	return ack.Found, err
}

func TestMachineLeaseWatchMeasuresCancelToJobProcessExit(t *testing.T) {
	home := t.TempDir()
	controller, err := wingd.New(wingd.Config{Home: home, Version: "test", Sampler: cancelProcessSampler{}, HeadroomFraction: -1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- controller.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-controller.Ready():
	case err := <-done:
		done <- err
		t.Fatalf("controller startup: %v", err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	admission := MachineAdmission(home, "test")
	started := make(chan *protocolSession, 1)
	entered := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- admission.node(ctx, localAdmissionSeal(t, localAdmissionOptions()), localAdmissionRow("job"), func(ctx context.Context) error {
			session, err := startProtocolSession(ctx, ProtocolSessionConfig{
				Command: []string{binary, "-test.run=^TestProtocolSessionChild$", "--", "cancel"}, Environment: testProcessEnv(t, "GORACE=atexit_sleep_ms=0"),
				ParseFrame: protocolTestCodec,
				Log: func(_ context.Context, log nodewire.FrameLog) error {
					if log.Message == "entered" {
						close(entered)
					}
					return nil
				},
			})
			if session != nil {
				defer func() { _ = session.Close() }()
			}
			if err != nil {
				started <- nil
				return err
			}
			_, err = session.Request(ctx, nodewire.Request{
				Op: nodewire.OpHello, Protocol: nodewire.Version,
				Engine: &nodewire.EngineIdentity{Version: "test"}, Runner: &nodewire.RunnerIdentity{Name: "local", Type: "local", Labels: []string{}},
			})
			if err != nil {
				started <- nil
				return err
			}
			started <- session
			_, err = session.Request(ctx, nodewire.Request{Op: nodewire.OpRunStep, Job: "job", Step: "body", Attempt: 1, Settled: []string{}})
			return errors.Join(err, context.Cause(ctx))
		})
	}()
	var session *protocolSession
	select {
	case session = <-started:
	case err := <-finished:
		t.Fatalf("admission failed: %v", err)
	}
	if session == nil {
		t.Fatalf("start admitted process: %v", <-finished)
	}
	select {
	case <-entered:
	case err := <-finished:
		t.Fatalf("job startup: %v", err)
	}
	start := time.Now()
	found, err := cancelMachineLease(t.Context(), home, testRunID)
	if err != nil || !found {
		stop()
		<-finished
		t.Fatalf("cancel lease: found=%t error=%v", found, err)
	}
	<-session.process.LeaderExited()
	latency := time.Since(start)
	if err := <-finished; !errors.As(err, new(*lease.CancelError)) {
		t.Fatalf("job did not stop through its lease watch: %v", err)
	}
	t.Logf("cancel request to observed job process exit over the verified API socket: %s", latency)
}

func TestQueuedMachineCancellationReportsCancelledWithoutStarting(t *testing.T) {
	home := t.TempDir()
	controller, err := wingd.New(wingd.Config{Home: home, Version: "test", Sampler: cancelProcessSampler{}, HeadroomFraction: -1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)
	go func() { done <- controller.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-controller.Ready():
	case err := <-done:
		done <- err
		t.Fatalf("controller startup: %v", err)
	}
	client, err := wingdclient.EnsureDaemon(t.Context(), wingdclient.Options{Home: home, Version: "test", NoTakeover: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	held, err := client.Acquire(t.Context(), wingwire.AdmissionRequest{RunID: "blocker", Resources: wingwire.HostResources{Cores: 2}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Release(); err != nil {
			t.Error(err)
		}
	})
	input, state, host, processes := claimedNodeFixture(t)
	input.Attempt, state.row.Attempt = 0, 0
	admission := MachineAdmission(home, "test")
	queued := false
	admission.Queued = func(ctx context.Context, _ runspec.NodeRef, _ wingwire.Queued) {
		if queued {
			return
		}
		queued = true
		found, err := cancelMachineLease(ctx, home, input.Accepted.RunID)
		if err != nil || !found {
			t.Errorf("cancel queued run: found=%t error=%v", found, err)
		}
	}
	host.Admission = ComposeStartGate(state, admission, false)
	err = host.Execute(t.Context(), input)
	if !queued || len(*processes) != 0 || len(state.changes) != 1 {
		t.Fatalf("queued=%t processes=%d changes=%+v error=%v", queued, len(*processes), state.changes, err)
	}
	result := state.changes[0].Extra.Result
	if state.changes[0].Cause != runstate.CauseReport || result.Outcome != runstate.NodeCancelled || result.Reason != string(hosterr.ReasonCancelled) || state.row.Attempt != 0 {
		t.Fatalf("queued cancellation reported %s/%s attempt=%d: %v", result.Outcome, result.Reason, state.row.Attempt, err)
	}
}
