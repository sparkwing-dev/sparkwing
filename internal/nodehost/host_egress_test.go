package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestRawStdoutCountsAsProgress(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	var progress int
	var output []nodewire.FrameLog
	logs := &planningLogs{known: true, masker: secrets.NewMasker(), sink: func(_ context.Context, frame nodewire.FrameLog) error { output = append(output, frame); return nil }}
	session := &protocolSession{logCtx: t.Context(), cfg: ProtocolSessionConfig{output: logs, Activity: ExecutorActivity{Progress: func() { progress++ }}}}
	session.streams.Add(1)
	go session.readProtocolText(r, "info")
	if _, err := w.Write([]byte("raw line\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	session.streams.Wait()
	if progress == 0 || len(output) != 1 || output[0].Message != "raw line" || output[0].TS == "" {
		t.Fatalf("progress=%d output=%+v", progress, output)
	}
	if err := logs.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestIdleOutputFlushesOnlySafePartialLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		masker := secrets.NewMasker()
		if err := masker.Register("private-token"); err != nil {
			t.Fatal(err)
		}
		var frames []nodewire.FrameLog
		logs := planningLogs{known: true, masker: masker, sink: func(_ context.Context, frame nodewire.FrameLog) error { frames = append(frames, frame); return nil }}
		if err := logs.text(t.Context(), "info", "safe pri", false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
		synctest.Wait()
		if len(frames) != 1 || frames[0].Message != "safe " {
			t.Fatalf("idle output = %+v", frames)
		}
		if err := logs.text(t.Context(), "info", "vate-token\n", false); err != nil {
			t.Fatal(err)
		}
		if len(frames) != 2 || frames[1].Message != "***" {
			t.Fatalf("tail escaped = %+v", frames)
		}
		if err := logs.finish(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestHostMasksBytesBeforeLineSplitting(t *testing.T) {
	masker := secrets.NewMasker()
	if err := masker.Register("first-line\nsecond-line"); err != nil {
		t.Fatal(err)
	}
	for _, gated := range []bool{false, true} {
		var output []string
		logs := planningLogs{known: !gated, masker: masker, sink: func(_ context.Context, frame nodewire.FrameLog) error {
			output = append(output, frame.Message)
			return nil
		}}
		chunks := []string{"safe\nfirst-", "line\nsecond-", "line\nafter"}
		for _, chunk := range chunks {
			if err := logs.text(t.Context(), "info", chunk, false); err != nil {
				t.Fatal(err)
			}
		}
		if err := logs.text(t.Context(), "info", "", true); err != nil {
			t.Fatal(err)
		}
		if gated {
			if len(output) != 0 {
				t.Fatal("released bytes before discovery")
			}
			if err := logs.release(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := strings.Join(output, "\n"); got != "safe\n***\nafter" {
			t.Fatalf("output=%q", got)
		}
	}
}

func TestHostStreamSinkFailureStopsOutput(t *testing.T) {
	failure := errors.New("log sink failed")
	logs := planningLogs{known: true, masker: secrets.NewMasker(), sink: func(context.Context, nodewire.FrameLog) error { return failure }}
	if err := logs.text(t.Context(), "info", "line\n", false); !errors.Is(err, failure) {
		t.Fatalf("lost sink failure: %v", err)
	}
	if err := logs.finish(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("lost finish failure: %v", err)
	}
}

func TestGeneratedDeclarationsRegisterRawDefaultsAndListItemsBeforeRelease(t *testing.T) {
	masker := secrets.NewMasker()
	var output strings.Builder
	logs := planningLogs{known: true, masker: masker, sink: func(_ context.Context, frame nodewire.FrameLog) error { output.WriteString(frame.Message); return nil }}
	session := protocolSession{logCtx: t.Context(), cfg: ProtocolSessionConfig{output: &logs, Masks: NewMaskRegistry(masker)}}
	raw := " first-private , second-private "
	spec := runspec.Spec{Request: runspec.SealedRequest{Request: runspec.Request{RequestedArgs: map[string]string{"later": raw}}}, Resolved: runspec.Resolved{Args: map[string]string{"later": "first-private,second-private"}}}
	def := "abc, default-first, default-second"
	result := nodewire.EvalResult{DeclarationsKnown: true, Arguments: []nodewire.ArgumentDescription{{Name: "later", Type: "[]string", Secret: true, Default: &def}}}
	session.gateDeclarations()
	if err := logs.write(t.Context(), nodewire.FrameLog{Message: raw + def + " first-private second-private"}); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatal("generator output escaped the gate")
	}
	if err := session.releaseDeclarations(spec, result); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "private") || strings.Contains(output.String(), "default") {
		t.Fatalf("unmasked output %q", output.String())
	}
	if masker.Mask("abc") != "abc" || strings.Contains(output.String(), secrets.ShortValueWarning) {
		t.Fatalf("short generator default masked or warned: %s", &output)
	}
	projection, err := generatorRegistration(spec, result.Arguments)
	if err != nil {
		t.Fatal(err)
	}
	fresh := secrets.NewMasker()
	for _, value := range projection.Values {
		if err := fresh.Register(value); err != nil {
			t.Fatal(err)
		}
	}
	if fresh.Mask(raw+def+"first-private second-private") != masker.Mask(raw+def+"first-private second-private") {
		t.Fatal("fresh host lost generator registration semantics")
	}
}

func TestFailedGeneratorWithholdsUnclassifiedOutputAndError(t *testing.T) {
	var output strings.Builder
	masker := secrets.NewMasker()
	logs := planningLogs{known: true, masker: masker, sink: func(_ context.Context, frame nodewire.FrameLog) error { output.WriteString(frame.Message); return nil }}
	session := protocolSession{logCtx: t.Context(), cfg: ProtocolSessionConfig{output: &logs, Masks: NewMaskRegistry(masker)}}
	session.gateDeclarations()
	if err := logs.text(t.Context(), "info", "unknown-private-value\n", false); err != nil {
		t.Fatal(err)
	}
	err := session.releaseDeclarations(runspec.Spec{}, nodewire.EvalResult{})
	if err == nil || !strings.Contains(err.Error(), "withheld") {
		t.Fatal("failed generator did not withhold error details")
	}
	if err := logs.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "unknown-private-value") {
		t.Fatal("failed generator released its output")
	}
}

func TestResumedOwnerLoadsAcceptedExpansionRegistrations(t *testing.T) {
	state, _, _ := newOwnerFixture(t, true)
	projection, err := runspec.BuildSecretRegistration(runspec.Request{}, runspec.Resolved{SecretRegistration: runspec.SecretRegistration{Defaults: []runspec.SecretValue{{Raw: "generated-private"}}}})
	if err != nil {
		t.Fatal(err)
	}
	state.snapshot.Expansions = append(state.snapshot.Expansions, runstate.AcceptedExpansionRow{Registration: projection})
	accepted, err := ownerAccepted(state.snapshot.Run)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewMaskRegistry(secrets.NewMasker())
	if err := registry.initializeSnapshot(state.snapshot, accepted); err != nil {
		t.Fatal(err)
	}
	if !registry.ContainsSecret("generated-private") {
		t.Fatal("resumed owner lost generated registrations")
	}
}

func TestPlanningFailureMasksCanonicalPayloads(t *testing.T) {
	masker := secrets.NewMasker()
	if err := masker.Register("private-default"); err != nil {
		t.Fatal(err)
	}
	planner := SDKPlanner{Masker: masker}
	source := &apierr.Error{Code: "failure-private-default", Message: "private-default", Hint: "private-default", Details: map[string]any{"token": "private-default"}}
	var result *apierr.Error
	if !errors.As(planner.planningError(t.Context(), nil, source, true, PlanningProcessInput{Entrypoint: "Build"}), &result) {
		t.Fatal("lost canonical error")
	}
	raw, _ := json.Marshal(result)
	if strings.Contains(string(raw), "private-default") || result.Code != hosterr.Internal {
		t.Fatalf("unmasked planning error: %s", raw)
	}
}

func TestPlanningCannotProceedWithUnknownPipelineDeclarations(t *testing.T) {
	planner, input, fixture, processes := sdkPlanningFixture(t)
	start := planner.Start
	planner.Start = func(ctx context.Context, in PlanningProcessInput, log func(context.Context, nodewire.FrameLog) error) (ExecutorProcess, error) {
		process, err := start(ctx, in, log)
		proc := process.(*executorProcess)
		answer := proc.answer
		proc.answer = func(ctx context.Context, request nodewire.Request) (any, error) {
			if request.Op == nodewire.OpDescribe {
				return nodewire.DescribeDoc{Pipelines: []nodewire.PipelineDescription{{Name: input.Entrypoint, Args: []nodewire.ArgumentDescription{}}, {Name: "broken", Error: &apierr.Error{Code: apierr.SDKError, Message: "unknown-private"}}}}, nil
			}
			return answer(ctx, request)
		}
		return process, err
	}
	_, err := planner.Prepare(t.Context(), input, fixture.input)
	if err == nil || strings.Contains(err.Error(), "unknown-private") {
		t.Fatalf("incomplete discovery error=%v", err)
	}
	if len(*processes) != 1 {
		t.Fatal("started author plan after incomplete discovery")
	}
}

func TestPlanningUnknownPipelineNamesTheEntrypointToRegister(t *testing.T) {
	planner, input, fixture, _ := sdkPlanningFixture(t)
	input.Entrypoint = "Build"
	start := planner.Start
	planner.Start = func(ctx context.Context, in PlanningProcessInput, log func(context.Context, nodewire.FrameLog) error) (ExecutorProcess, error) {
		process, err := start(ctx, in, log)
		proc := process.(*executorProcess)
		answer := proc.answer
		proc.answer = func(ctx context.Context, request nodewire.Request) (any, error) {
			if request.Op == nodewire.OpDescribe {
				return nodewire.DescribeDoc{Pipelines: []nodewire.PipelineDescription{{Name: "registered-by-yaml-name", Args: []nodewire.ArgumentDescription{}}}}, nil
			}
			return answer(ctx, request)
		}
		return process, err
	}
	_, err := planner.Prepare(t.Context(), input, fixture.input)
	var failure *apierr.Error
	if !errors.As(err, &failure) || failure.Code != apierr.UnknownPipeline {
		t.Fatalf("planning error = %v, want unknown_pipeline", err)
	}
	if !strings.Contains(failure.Hint, strconv.Quote(input.Entrypoint)) {
		t.Fatalf("hint %q does not name the entrypoint %q the host looked up", failure.Hint, input.Entrypoint)
	}
	if !strings.Contains(failure.Message, `entrypoint "Build"`) || !strings.Contains(failure.Message, `registers "registered-by-yaml-name"`) || strings.Contains(failure.Message, "withheld") {
		t.Fatalf("message %q withholds the looked-up entrypoint or the registered names", failure.Message)
	}
}

func TestPlanningUnknownPipelineWithholdsNamesWhileDiscoveryIsIncomplete(t *testing.T) {
	planner, input, fixture, _ := sdkPlanningFixture(t)
	input.Entrypoint = "Build"
	start := planner.Start
	planner.Start = func(ctx context.Context, in PlanningProcessInput, log func(context.Context, nodewire.FrameLog) error) (ExecutorProcess, error) {
		process, err := start(ctx, in, log)
		proc := process.(*executorProcess)
		answer := proc.answer
		proc.answer = func(ctx context.Context, request nodewire.Request) (any, error) {
			if request.Op == nodewire.OpDescribe {
				return nodewire.DescribeDoc{Pipelines: []nodewire.PipelineDescription{{Name: "private-name", Args: []nodewire.ArgumentDescription{}}, {Name: "broken", Error: &apierr.Error{Code: apierr.SDKError, Message: "unknown-private"}}}}, nil
			}
			return answer(ctx, request)
		}
		return process, err
	}
	_, err := planner.Prepare(t.Context(), input, fixture.input)
	var failure *apierr.Error
	if !errors.As(err, &failure) || failure.Code != apierr.UnknownPipeline || !strings.Contains(failure.Message, `entrypoint "Build"`) {
		t.Fatalf("planning error = %v, want unknown_pipeline naming the entrypoint", err)
	}
	if strings.Contains(err.Error(), "private-name") || strings.Contains(err.Error(), "unknown-private") {
		t.Fatalf("incomplete discovery leaked author text: %v", err)
	}
}

func TestPlanningUnlistedPipelineSuggestsTheListedName(t *testing.T) {
	for _, tc := range []struct {
		invoked, message, hint string
		listed                 []string
	}{
		{
			invoked: "biuld", listed: []string{"build", "deploy"},
			message: `no pipeline named "biuld": sparkwing.yaml does not list it and the SDK does not register it`,
			hint:    "Did you mean \"build\"? Run `sparkwing pipeline list` to see the pipeline names.",
		},
		{
			invoked: "zzz", listed: []string{"build"},
			message: `no pipeline named "zzz": sparkwing.yaml does not list it and the SDK does not register it`,
			hint:    "Run `sparkwing pipeline list` to see the pipeline names.",
		},
	} {
		planner, input, fixture, _ := sdkPlanningFixture(t)
		input.Run.Pipeline, input.Entrypoint, input.Listed = tc.invoked, tc.invoked, tc.listed
		start := planner.Start
		planner.Start = func(ctx context.Context, in PlanningProcessInput, log func(context.Context, nodewire.FrameLog) error) (ExecutorProcess, error) {
			process, err := start(ctx, in, log)
			proc := process.(*executorProcess)
			answer := proc.answer
			proc.answer = func(ctx context.Context, request nodewire.Request) (any, error) {
				if request.Op == nodewire.OpDescribe {
					return nodewire.DescribeDoc{Pipelines: []nodewire.PipelineDescription{{Name: "Build", Args: []nodewire.ArgumentDescription{}}}}, nil
				}
				return answer(ctx, request)
			}
			return process, err
		}
		_, err := planner.Prepare(t.Context(), input, fixture.input)
		var failure *apierr.Error
		if !errors.As(err, &failure) || failure.Code != apierr.UnknownPipeline || failure.Message != tc.message || failure.Hint != tc.hint {
			t.Errorf("%s: planning error = %#v, want message %q hint %q", tc.invoked, failure, tc.message, tc.hint)
		}
	}
}

func TestAPromptWrittenBeforeTheGateAppearsAfterRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output []string
		logs := &planningLogs{known: true, masker: secrets.NewMasker(), sink: func(_ context.Context, frame nodewire.FrameLog) error {
			output = append(output, frame.Message)
			return nil
		}}
		if err := logs.text(t.Context(), "info", "Continue? ", false); err != nil {
			t.Fatal(err)
		}
		logs.gate()
		if err := logs.release(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := strings.Join(output, "|"); got != "Continue? " {
			t.Errorf("output after release = %q, want the prompt", got)
		}
	})
}

func TestReleasingAGateNothingWasWrittenBehindStoresNothing(t *testing.T) {
	logs := &planningLogs{known: true, masker: secrets.NewMasker(), sink: func(_ context.Context, frame nodewire.FrameLog) error {
		t.Errorf("stored %q", frame.Message)
		return nil
	}}
	logs.gate()
	if err := logs.release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestGeneratorIsRefusedWhenItsOutputCannotBeHeld(t *testing.T) {
	requests := 0
	hidden := struct{ ExecutorProcess }{&scriptedSDK{request: func(context.Context, nodewire.Request) (nodewire.Reply, error) {
		requests++
		return nodewire.Reply{}, nil
	}}}
	for name, process := range map[string]ExecutorProcess{"process": hidden, "tracked process": &computingProcess{ExecutorProcess: hidden}} {
		if _, err := (&sdkCode{}).eval(t.Context(), &executorSession{process: process}, NodeInput{}, "generate", "generate", nil, nil); err == nil || !strings.Contains(err.Error(), "cannot hold generator output") {
			t.Errorf("%s: generator error = %v, want a refusal", name, err)
		}
	}
	if requests != 0 {
		t.Errorf("a refused generator still ran %d times", requests)
	}
}

func TestAPromptWrittenBeforeTheGateSurvivesAFailedGenerator(t *testing.T) {
	var output []string
	logs := &planningLogs{known: true, masker: secrets.NewMasker(), sink: func(_ context.Context, frame nodewire.FrameLog) error {
		output = append(output, frame.Message)
		return nil
	}}
	if err := logs.text(t.Context(), "info", "Continue? ", false); err != nil {
		t.Fatal(err)
	}
	logs.gate()
	if err := logs.text(t.Context(), "info", "generated-private-default\n", false); err != nil {
		t.Fatal(err)
	}
	if err := logs.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(output, "|"); !strings.Contains(got, "Continue? ") || !strings.Contains(got, "output withheld") || strings.Contains(got, "generated-private-default") {
		t.Errorf("output after a failed generator = %q, want the prompt and a withheld notice", got)
	}
}

func TestAReleasedPartialLineOutlivesItsEvaluation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output []string
		masker := secrets.NewMasker()
		logs := &planningLogs{known: true, masker: masker, sink: func(ctx context.Context, frame nodewire.FrameLog) error {
			if err := context.Cause(ctx); err != nil {
				return err
			}
			output = append(output, frame.Message)
			return nil
		}}
		evaluation, cancel := context.WithCancel(t.Context())
		process := &gatedOutputSDK{
			protocolSession: &protocolSession{logCtx: t.Context(), cfg: ProtocolSessionConfig{output: logs, Masks: NewMaskRegistry(masker)}},
			write:           func() error { return logs.text(t.Context(), "info", "Continue? ", false) },
		}
		input := NodeInput{Accepted: AcceptedRun{Spec: []byte(`{}`)}}
		if _, err := (&sdkCode{}).eval(evaluation, &executorSession{process: process}, input, "generate", "generate", nil, nil); err != nil {
			t.Fatal(err)
		}
		cancel()
		time.Sleep(time.Second)
		synctest.Wait()
		if got := strings.Join(output, "|"); got != "Continue? " || logs.err != nil {
			t.Errorf("output after the evaluation ended = %q, %v, want the partial line", got, logs.err)
		}
	})
}

type gatedOutputSDK struct {
	*protocolSession
	write func() error
}

func (p *gatedOutputSDK) Request(_ context.Context, request nodewire.Request) (nodewire.Reply, error) {
	return nodewire.Reply{ID: request.ID, OK: true, Result: []byte(`{"value":{"jobs":[]},"declarations_known":true}`)}, p.write()
}
