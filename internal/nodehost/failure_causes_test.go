package nodehost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func requireCause(t *testing.T, err error, want ...string) {
	t.Helper()
	for _, part := range want {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %v, want it to name %q", err, part)
		}
	}
}

func TestEveryUserOfTheRunSealNamesTheMismatch(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*AcceptedRun)
		want   []string
	}{
		"missing hash": {func(a *AcceptedRun) { a.SpecHash = "" }, []string{"incomplete", "spec hash \"\""}},
		"damaged spec": {func(a *AcceptedRun) { a.Spec = a.Spec[:9] }, []string{"decode the accepted spec of run run", "unexpected end of JSON input"}},
		"spec hash":    {func(a *AcceptedRun) { a.SpecHash = "other" }, []string{"has hash \"seal\", want \"other\""}},
		"plan hash":    {func(a *AcceptedRun) { a.PlanHash = "other" }, []string{"names plan hash", "want \"other\""}},
	} {
		t.Run(name, func(t *testing.T) {
			input, state, _, _ := executorFixture(t)
			tc.change(&input.Accepted)
			_, err := NewNodeInput(input.Accepted, state.row, input.Engine, input.GrantedRunner)
			requireCause(t, err, tc.want...)
			err = (&LocalAdmission{Daemon: newFakeDaemon()}).node(t.Context(), input.Accepted, state.row, nil)
			requireCause(t, err, tc.want...)
			_, err = SDKEnvironment{Store: state}.job(t.Context(), procenv.Attempt, input.Accepted, input.NodeID, int64(input.Generation), input.SpecHash, input.GrantedRunner)
			requireCause(t, err, tc.want...)
		})
	}
}

func TestRefusedAwardNamesWhatIsMissing(t *testing.T) {
	input, _, host, _ := claimedNodeFixture(t)
	input.Entry, input.Authority.Holder = nil, ""
	requireCause(t, host.Execute(t.Context(), input), `run "run"`, `job "build"`, `holder ""`)
}

func TestServiceRequestRefusalNamesTheFieldAndLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		target any
		want   string
	}{
		"duplicate": {`{"message":"a","message":"b"}`, &nodewire.AnnotationRequest{}, `duplicate service request field "message"`},
		"null":      {`{"message":null}`, &nodewire.AnnotationRequest{}, `field "message" cannot be null`},
		"missing":   {`{}`, &nodewire.SummaryRequest{}, `missing field "markdown"`},
		"unknown":   {`{"message":"a","shade":"red"}`, &nodewire.AnnotationRequest{}, `"shade"`},
		"damaged":   {`{"message":`, &nodewire.AnnotationRequest{}, `field "message": unexpected EOF`},
		"oversize":  {`{"audience":"` + strings.Repeat("x", 4<<10) + `"}`, &processOIDCRequest{}, "limit of 4096 bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			requireCause(t, decodeService(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)), tc.target), tc.want)
		})
	}
	err := decodeService(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"value":918273645}`)), &nodewire.MaskRequest{})
	requireCause(t, err, "value")
	if strings.Contains(err.Error(), "918273645") {
		t.Fatalf("the refusal of a mask quotes it: %v", err)
	}
}

func TestMemoInputRefusalNamesTheInput(t *testing.T) {
	_, err := memoInputValue(t.Context(), nodewire.MemoInput{Kind: "tree", Root: "../elsewhere"}, t.TempDir(), procenv.Env{})
	requireCause(t, err, `"../elsewhere"`)
	_, err = memoInputValue(t.Context(), nodewire.MemoInput{Kind: "moon-phase"}, t.TempDir(), procenv.Env{})
	requireCause(t, err, `"moon-phase"`)
}

func TestNativeDelegationSaysWhichPartIsMissing(t *testing.T) {
	for want, change := range map[string]func(*NativeProcesses){
		"process authorities":       func(p *NativeProcesses) { p.Authorities = nil },
		"mask registry":             func(p *NativeProcesses) { p.Masks = nil },
		"http or https service URL": func(p *NativeProcesses) { p.URL = "http://user:hunter2@host" },
	} {
		processes, lookup, spec, services := nativeProcessesFixture(t)
		change(processes)
		_, err := processes.Delegate(t.Context(), lookup, spec, services)
		requireCause(t, err, want)
		if strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("the refusal quotes the URL: %v", err)
		}
	}
}

func TestOwnerScheduleFailuresNameTheRunAndJob(t *testing.T) {
	accepted := AcceptedRun{RunID: "run-7"}
	row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run-7", NodeID: "fan"}}
	requireCause(t, (&OwnerHost{}).execute(t.Context(), t.Context(), RunInput{}, accepted, &source.Entry{}, store.ReconcileRequest{}, localTurn{}), "run-7", "host false")
	requireCause(t, (&OwnerHost{}).expand(t.Context(), RunInput{}, accepted, nil, row), "run-7", "fan")
	requireCause(t, (&OwnerHost{}).commitExpansion(t.Context(), row, runstate.Actor{}, nil, runspec.SecretRegistration{}, nil), "run-7", "fan")
	_, err := (&OwnerHost{}).finish(t.Context(), RunInput{RunID: "run-7"}, store.ScheduleDecision{Outcome: "undecided"})
	requireCause(t, err, "run-7", `"undecided"`)

	input, state, _, _ := executorFixture(t)
	err = (&OwnerHost{}).executeAward(t.Context(), t.Context(), RunInput{GrantedRunner: input.GrantedRunner}, input.Accepted, input.Entry, runstate.ReconciledNode{Node: state.row, Bearer: []byte("bearer")}, nil)
	requireCause(t, err, "run run job build", "private award adoption")
}

func TestSDKReplyFailuresSayWhatWasInvalid(t *testing.T) {
	for want, result := range map[string]string{
		"null is not a typed wire value": `{"value":true,"arguments":null}`,
		"invalid skip_if eval result":    `{"value":"yes"}`,
	} {
		process := &scriptedSDK{request: func(_ context.Context, request nodewire.Request) (nodewire.Reply, error) {
			return nodewire.Reply{ID: request.ID, OK: true, Result: json.RawMessage(result)}, nil
		}}
		err := (&executorSession{process: process}).call(t.Context(), nodewire.Request{Op: nodewire.OpEval}, &nodewire.EvalResult{}, "skip_if")
		requireCause(t, err, want)
	}
	row := runstate.NodeRow{Spec: json.RawMessage(`{"id":7}`)}
	_, err := (&sdkCode{}).readResult(t.Context(), row, StorageBinding{Bytes: struct{ blob.Store }{}})
	requireCause(t, err, "generator source declaration is invalid: json: cannot unmarshal number")
}

func TestProtocolPipeFailuresCarryTheIOError(t *testing.T) {
	closed, err := os.CreateTemp(t.TempDir(), "pipe")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	session := &protocolSession{requests: closed}
	requireCause(t, session.writeProtocolRequest(nodewire.Request{ID: "1", Op: nodewire.OpDescribe}), "write SDK request", os.ErrClosed.Error())
	requireCause(t, session.writeHostLine(nodewire.ExecDone{}), "write SDK command result", os.ErrClosed.Error())
}
