package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type fakeLogReader struct {
	read   func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error)
	search func(context.Context, controllerwire.LogSearchQuery) (controllerwire.LogSearchPage, error)
}

func (f fakeLogReader) ReadLogs(ctx context.Context, run string, q controllerwire.LogQuery) (controllerwire.LogPage, error) {
	return f.read(ctx, run, q)
}

func (f fakeLogReader) SearchLogs(ctx context.Context, q controllerwire.LogSearchQuery) (controllerwire.LogSearchPage, error) {
	return f.search(ctx, q)
}

func logInvocation(t *testing.T, args ...string) clisurface.Invocation {
	t.Helper()
	inv, err := clisurface.Parse("sparkwing", append([]string{"runs"}, args...))
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func jobLogRecord(run, line string) controllerwire.LogRecord {
	return controllerwire.LogRecord{RunID: run, LineNo: 3, Line: line, Subject: &blob.LogSubject{Kind: blob.LogJobAttempt, Team: "t1", RunID: run, Attempt: &runspec.AttemptIdentity{Team: "t1", RunID: run, NodeID: "build", Attempt: 2, Generation: 1}}}
}

func TestRunLogsPagesAndFollowsUntilPersistedCompletion(t *testing.T) {
	var output, diagnostics bytes.Buffer
	calls, waits := 0, 0
	reader := fakeLogReader{read: func(_ context.Context, run string, q controllerwire.LogQuery) (controllerwire.LogPage, error) {
		if run != "412" || !q.Tree || q.Tail == nil || *q.Tail != 0 {
			t.Fatalf("selection changed: run=%s query=%+v", run, q)
		}
		calls++
		switch calls {
		case 1:
			return controllerwire.LogPage{Records: []controllerwire.LogRecord{jobLogRecord("r1", "first")}, Truncated: true, NextCursor: "page-2"}, nil
		case 2:
			if q.Cursor != "page-2" {
				t.Fatalf("cursor = %s", q.Cursor)
			}
			return controllerwire.LogPage{NextCursor: "page-2"}, nil
		default:
			if q.Cursor != "page-2" {
				t.Fatalf("cursor = %s", q.Cursor)
			}
			return controllerwire.LogPage{Records: []controllerwire.LogRecord{{RunID: "child", Subject: &blob.LogSubject{Kind: blob.LogOwnerUnit, Team: "t1", RunID: "child", Unit: &blob.LogUnit{Kind: blob.LogPlan, Generation: 1}}, LineNo: 1, Line: "planned"}}, Complete: true}, nil
		}
	}}
	err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "412", "--tree", "--tail", "0", "--follow", "-o", "json"), reader, nil, &output, &diagnostics, func(context.Context, time.Duration) error { waits++; return nil })
	if err != nil || calls != 3 || waits != 1 || !strings.Contains(output.String(), `"kind":"owner_unit"`) || !strings.Contains(output.String(), `"job_id":"build"`) || strings.Contains(output.String(), "node_id") {
		t.Fatalf("calls=%d waits=%d output=%s err=%v", calls, waits, &output, err)
	}
}

func TestRunLogSearchPreservesFiltersMatchesAndContinuation(t *testing.T) {
	for _, verb := range []string{"grep"} {
		t.Run(verb, func(t *testing.T) {
			var output, diagnostics bytes.Buffer
			reader := fakeLogReader{search: func(_ context.Context, q controllerwire.LogSearchQuery) (controllerwire.LogSearchPage, error) {
				if q.Pattern != "fatal" || q.Job != "build" || q.MaxMatches != 0 || q.Runs.Limit != 7 || q.Runs.Cursor != "old" || q.Runs.Pipeline != "test" || q.Runs.Status != "failed" || q.Runs.SHA != "abc" || strings.Join(q.Runs.Branches, ",") != "main,!release" || q.Runs.StartedAfter.Format("2006-01-02") != "2026-10-01" {
					t.Fatalf("query = %+v", q)
				}
				return controllerwire.LogSearchPage{Matches: []controllerwire.LogRecord{jobLogRecord("r1", "fatal error"), jobLogRecord("r1", "fatal again"), jobLogRecord("r2", "fatal")}, Truncated: true, NextCursor: "next"}, nil
			}}
			inv := logInvocation(t, verb, "--grep", "fatal", "--job", "build", "--max-matches", "0", "--limit", "7", "--cursor", "old", "--pipeline", "test", "--status", "failed", "--sha", "abc", "--branch", "main,!release", "--started-after", "2026-10-01", "-q", "-o", "plain")
			if err := observeRunLogs(t.Context(), inv, reader, nil, &output, &diagnostics, nil); err != nil {
				t.Fatal(err)
			}
			if output.String() != "r1\nr2\n" || !strings.Contains(diagnostics.String(), "next") {
				t.Fatalf("output=%q diagnostics=%q", output.String(), diagnostics.String())
			}
		})
	}
}

func TestRunLogsRejectInvalidUsageBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--run", "r1", "--pipeline", "build"}, {"--run", "r1", "--tail", "0", "--head", "0"}, {"--run", "r1", "--tail", "-1"}, {"--run", "r1", "--lines", "3:2"}, {"--grep", "fatal", "--follow"}, {"--grep", "fatal", "--max-matches", "-1"},
	} {
		if err := runRunsLogsArgs(t.Context(), "logs", args); exitCodeFor(err) != 2 {
			t.Fatalf("args=%v err=%v exit=%d", args, err, exitCodeFor(err))
		}
	}
	for _, args := range [][]string{
		{}, {"--run", "r1"}, {"--run", "r1", "--grep", "fatal", "--pipeline", "build"}, {"--run", "r1", "--grep", "fatal", "--cursor", "old"}, {"--run", "r1", "--grep", "fatal", "-q"},
	} {
		if err := runRunsLogsArgs(t.Context(), "grep", args); exitCodeFor(err) != 2 {
			t.Fatalf("grep args=%v err=%v exit=%d", args, err, exitCodeFor(err))
		}
	}
}

func TestRunLogsPropagatesFailuresAndIncompleteFollow(t *testing.T) {
	var out bytes.Buffer
	failure := &apierr.Error{Code: hosterr.Forbidden, Message: "revoked"}
	reader := fakeLogReader{read: func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
		return controllerwire.LogPage{}, failure
	}}
	err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "r1"), reader, nil, &out, &out, nil)
	if !errors.Is(err, failure) || exitCodeFor(err) != exitRefused {
		t.Fatalf("error = %v", err)
	}
	reader.read = func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
		return controllerwire.LogPage{NextCursor: "live"}, nil
	}
	err = observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "r1", "--follow"), reader, nil, &out, &out, func(context.Context, time.Duration) error { return context.Canceled })
	if !errors.Is(err, context.Canceled) || exitCodeFor(err) != 3 {
		t.Fatalf("error = %v", err)
	}
	reader.read = func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
		return controllerwire.LogPage{Records: []controllerwire.LogRecord{jobLogRecord("r1", "hello")}, NextCursor: "same", Truncated: true}, nil
	}
	err = observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "r1", "--cursor", "same"), reader, nil, &out, &out, nil)
	if exitCodeFor(err) != 3 {
		t.Fatalf("repeated cursor error = %v", err)
	}
}

func TestRunLogSearchLookbackAndEmptyPageRemainExplicit(t *testing.T) {
	inv := logInvocation(t, "grep", "--grep", "fatal", "--since", "7d", "--limit", "5001", "-q", "-o", "json")
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	query, err := parseLogSearch(inv, now)
	if err != nil || !query.Runs.StartedAfter.Equal(now.Add(-7*24*time.Hour)) || query.Runs.Limit != 5001 || query.MaxMatches != 5 {
		t.Fatalf("query=%+v err=%v", query, err)
	}
	reader := fakeLogReader{search: func(context.Context, controllerwire.LogSearchQuery) (controllerwire.LogSearchPage, error) {
		return controllerwire.LogSearchPage{Truncated: true, NextCursor: "older-runs"}, nil
	}}
	var out, diagnostics bytes.Buffer
	if err := observeRunLogs(t.Context(), inv, reader, nil, &out, &diagnostics, nil); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 || !strings.Contains(diagnostics.String(), `"next_cursor":"older-runs"`) {
		t.Fatalf("out=%q diagnostics=%q", out.String(), diagnostics.String())
	}
}

func TestRunLogsRetainsSelectionAndPlainOutput(t *testing.T) {
	inv := logInvocation(t, "logs", "--run", "412", "--job", "build", "--head", "2", "--lines", "2:4", "--since", "7d", "--no-events", "-o", "plain")
	reader := fakeLogReader{read: func(_ context.Context, run string, query controllerwire.LogQuery) (controllerwire.LogPage, error) {
		if run != "412" || query.Job != "build" || query.Head == nil || *query.Head != 2 || query.Lines != "2:4" || query.Grep != "" || query.Since != 7*24*time.Hour || !query.NoEvents {
			t.Fatalf("run=%s query=%+v", run, query)
		}
		return controllerwire.LogPage{Records: []controllerwire.LogRecord{jobLogRecord("r1", "fatal error")}, Complete: true}, nil
	}}
	var output bytes.Buffer
	if err := observeRunLogs(t.Context(), inv, reader, nil, &output, &output, nil); err != nil || output.String() != "fatal error\n" {
		t.Fatalf("output=%q err=%v", output.String(), err)
	}
}

func TestRunsGrepWithRunFiltersThatRunsLogs(t *testing.T) {
	inv := logInvocation(t, "grep", "--run", "412", "--job", "build", "--grep", "fatal", "--since", "7d", "-o", "plain")
	reader := fakeLogReader{
		read: func(_ context.Context, run string, query controllerwire.LogQuery) (controllerwire.LogPage, error) {
			if run != "412" || query.Job != "build" || query.Grep != "fatal" || query.Since != 7*24*time.Hour {
				t.Fatalf("run=%s query=%+v", run, query)
			}
			return controllerwire.LogPage{Records: []controllerwire.LogRecord{jobLogRecord("412", "fatal error")}, Complete: true}, nil
		},
		search: func(context.Context, controllerwire.LogSearchQuery) (controllerwire.LogSearchPage, error) {
			t.Fatal("a single-run grep searched across runs")
			return controllerwire.LogSearchPage{}, nil
		},
	}
	var output bytes.Buffer
	if err := observeRunLogs(t.Context(), inv, reader, nil, &output, &output, nil); err != nil || output.String() != "fatal error\n" {
		t.Fatalf("output=%q err=%v", output.String(), err)
	}
}

func TestRunLogsDistinguishesMissingRunFromEmptyLogs(t *testing.T) {
	reader := fakeLogReader{read: func(_ context.Context, run string, _ controllerwire.LogQuery) (controllerwire.LogPage, error) {
		if run == "missing" {
			return controllerwire.LogPage{}, &apierr.Error{Code: apierr.NotFound, Message: "run not found"}
		}
		return controllerwire.LogPage{Complete: true}, nil
	}}
	var output bytes.Buffer
	if err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "present"), reader, nil, &output, &output, nil); err != nil {
		t.Fatalf("empty logs: %v", err)
	}
	err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "missing"), reader, nil, &output, &output, nil)
	var failure *apierr.Error
	if !errors.As(err, &failure) || failure.Code != apierr.NotFound || exitCodeFor(err) != exitRefused {
		t.Fatalf("missing logs: %v", err)
	}
}

func TestRunLogSearchQuietJSONUsesObjects(t *testing.T) {
	reader := fakeLogReader{search: func(context.Context, controllerwire.LogSearchQuery) (controllerwire.LogSearchPage, error) {
		return controllerwire.LogSearchPage{Matches: []controllerwire.LogRecord{jobLogRecord("r1", "fatal"), jobLogRecord("r1", "fatal again")}}, nil
	}}
	var out, diagnostics bytes.Buffer
	if err := observeRunLogs(t.Context(), logInvocation(t, "grep", "--grep", "fatal", "-q", "-o", "json"), reader, nil, &out, &diagnostics, nil); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["run_id"] != "r1" || len(got) != 1 {
		t.Fatalf("quiet result=%s err=%v", &out, err)
	}
}

type logRoundTrip func(*http.Request) (*http.Response, error)

func (f logRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRunLogsTriggerFollowPreservesTransportAndBearer(t *testing.T) {
	var out bytes.Buffer
	options := client.EngineOptions{URL: "https://controller.example", Bearer: func(context.Context) (string, error) { return "secret", nil }, HTTP: &http.Client{Transport: logRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/api/v1/runs/r1/logs" || req.Header.Get("Authorization") != "Bearer secret" {
			t.Fatalf("request = %s", req.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"records":[],"next_cursor":"","truncated":false,"complete":true}`)), Header: make(http.Header)}, nil
	})}}
	if err := followControllerRunLogs(t.Context(), options, "r1", "plain", &out, io.Discard, waitStatusPoll, false, false); err != nil || out.Len() != 0 {
		t.Fatalf("follow=%q err=%v", out.String(), err)
	}
}

func TestRunLogsShowsTheErrorOfAJobThatFailedBeforeStarting(t *testing.T) {
	compiler := "install source entry: # pipeline\n./pipeline.go:91:26: cannot use *** as int value"
	reader := fakeLogReader{read: func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
		return controllerwire.LogPage{Records: []controllerwire.LogRecord{jobLogRecord("r1", "ran")}, Complete: true}, nil
	}}
	runs := &statusReader{details: []controllerwire.RunDetail{{ID: "r1", Status: "failed", Jobs: []controllerwire.JobDetail{
		{ID: "build", Status: "done", Outcome: "failed", Error: compiler},
		{ID: "test", Status: "done", Outcome: "failed", Error: "step failed"},
	}, Attempts: []controllerwire.AttemptDetail{{JobID: "test", Attempt: 1, Generation: 1}}}}}
	for _, tc := range []struct {
		args []string
		want []string
		not  string
	}{
		{[]string{"-o", "plain"}, []string{"ran\n", "build failed before it started", "its error:\n  install source entry: # pipeline\n  ./pipeline.go:91:26"}, "step failed"},
		{[]string{"--job", "test", "-o", "plain"}, []string{"ran\n"}, "before it started"},
		{[]string{"-o", "json"}, []string{`"event":"job_failed_before_start"`, `"job_id":"build"`, "cannot use *** as int value"}, "step failed"},
	} {
		var out bytes.Buffer
		if err := observeRunLogs(t.Context(), logInvocation(t, append([]string{"logs", "--run", "r1"}, tc.args...)...), reader, runs, &out, &out, nil); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%v: missing %q in:\n%s", tc.args, want, &out)
			}
		}
		if strings.Contains(out.String(), tc.not) {
			t.Errorf("%v: unexpected %q in:\n%s", tc.args, tc.not, &out)
		}
	}
}

func TestRunLogsShowsTheErrorOfARunThatFailedToPlan(t *testing.T) {
	compiler := "install source entry: # pipeline\njobs/broken.go:6:9: undefined: qaDeliberateUndefined"
	reader := fakeLogReader{read: func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
		return controllerwire.LogPage{Complete: true}, nil
	}}
	detail := controllerwire.RunDetail{ID: "r1", Status: "failed", Failure: compiler, Jobs: []controllerwire.JobDetail{}}
	detail.Inputs.Pipeline = "hello"
	runs := &statusReader{details: []controllerwire.RunDetail{detail}}
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"-o", "plain"}, []string{"run error:\n  install source entry: # pipeline\n  jobs/broken.go:6:9: undefined: qaDeliberateUndefined\n", "sparkwing pipeline plan --pipeline hello"}},
		{[]string{"--events-only", "-o", "plain"}, []string{"  jobs/broken.go:6:9: undefined: qaDeliberateUndefined\n"}},
		{[]string{"-o", "pretty"}, []string{"run failed:\n  install source entry: # pipeline\n  jobs/broken.go:6:9: undefined: qaDeliberateUndefined\n", "sparkwing pipeline plan --pipeline hello"}},
		{[]string{"-o", "json"}, []string{`"event":"run_error"`, "undefined: qaDeliberateUndefined", `"hint":"the pipeline failed to plan`, "sparkwing pipeline plan --pipeline hello"}},
	} {
		var out bytes.Buffer
		if err := observeRunLogs(t.Context(), logInvocation(t, append([]string{"logs", "--run", "r1"}, tc.args...)...), reader, runs, &out, &out, nil); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%v: missing %q in:\n%s", tc.args, want, &out)
			}
		}
	}
}

func TestRunLogsRendersEventPayloadsAsText(t *testing.T) {
	reader := fakeLogReader{read: func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
		return controllerwire.LogPage{Complete: true, Records: []controllerwire.LogRecord{
			{RunID: "r1", Event: "run_failed", LineNo: 1, Line: `{"reason":"plan_failed"}`},
			{RunID: "r1", Event: "job_started", JobID: "build", LineNo: 2, Line: `{}`},
			{RunID: "r1", Event: "job_retrying", JobID: "build", LineNo: 3, Line: `{"attempt":2,"reason":"exit 1"}`},
		}}, nil
	}}
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"-o", "plain"}, []string{"run failed: plan_failed\n", "job build started\n", "job build retrying: attempt=2 reason=exit 1\n"}},
		{[]string{"-o", "pretty"}, []string{"run | failed: plan_failed\n", "build | retrying: attempt=2 reason=exit 1\n"}},
		{[]string{"-o", "json"}, []string{`"line":"{\"reason\":\"plan_failed\"}"`}},
	} {
		var out bytes.Buffer
		if err := observeRunLogs(t.Context(), logInvocation(t, append([]string{"logs", "--run", "r1"}, tc.args...)...), reader, nil, &out, &out, nil); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%v: missing %q in:\n%s", tc.args, want, &out)
			}
		}
		if tc.args[1] != "json" && strings.Contains(out.String(), "{") {
			t.Errorf("%v: raw event payload in:\n%s", tc.args, &out)
		}
	}
}

func TestRunLogsRendersPersistedRunnerAndRetryPayloads(t *testing.T) {
	frame := `{"ts":"2026-10-30T17:35:03Z","level":"info","step":"run","event":"exec_line","msg":"raw-token=***"}`
	retry := `{"attempt":2,"Outcome":"failed","Reason":"sdk_error","MaskedError":"command failed (exit 1)","ExitCode":null,"Failure":{"job":"greet","stage":"action","error":{"code":"sdk_error","message":"command failed (exit 1)"}}}`
	reader := fakeLogReader{read: func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
		return controllerwire.LogPage{Complete: true, Records: []controllerwire.LogRecord{
			jobLogRecord("r1", frame),
			jobLogRecord("r1", `{"ts":"2026-10-30T17:35:04Z","level":"error","step":"run","event":"step_end","msg":"run","attrs":{"outcome":"failed","error":"command failed (exit 1)","cancelled_steps":["other"]}}`),
			{RunID: "r1", Event: "job_retrying", JobID: "greet", LineNo: 4, Line: retry},
		}}, nil
	}}
	for _, format := range []string{"plain", "pretty", "json"} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			if err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "r1", "-o", format), reader, nil, &out, &out, nil); err != nil {
				t.Fatal(err)
			}
			if format == "json" {
				var record controllerwire.LogRecord
				if err := json.NewDecoder(&out).Decode(&record); err != nil || record.Line != frame {
					t.Fatalf("JSON changed runner frame: %+v, %v", record, err)
				}
				return
			}
			wants := []string{"raw-token=***\n", "run: cancelled_steps=other error=command failed (exit 1) outcome=failed\n", "attempt=2 reason=sdk_error error=command failed (exit 1)\n"}
			if format == "pretty" {
				wants = []string{"build#2 | raw-token=***\n", "build#2 | run failed\n", "greet | retrying: attempt=2 reason=sdk_error error=command failed (exit 1)\n"}
			}
			for _, want := range wants {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in:\n%s", want, &out)
				}
			}
			if strings.Contains(out.String(), "{") {
				t.Fatalf("raw runner or transition JSON in:\n%s", &out)
			}
		})
	}
}

func TestRunLogsPreservesApplicationJSON(t *testing.T) {
	for _, line := range []string{`{"answer":42}`, `{"level":"info","answer":42}`, `{"attrs":{"answer":42}}`, `{"ts":"application time","msg":"application message"}`} {
		var out bytes.Buffer
		if err := writeLogRecord(&out, jobLogRecord("r1", line), "plain", false); err != nil || out.String() != line+"\n" {
			t.Fatalf("application output changed: %q, %v", &out, err)
		}
	}
}

func TestRunLogsRendersWarningsWithoutTimestampsAndKeepsAttributes(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{`{"ts":"","level":"warn","msg":"SkipIf predicate exceeded its budget; continuing without skipping","attrs":{"predicate":1}}`, "SkipIf predicate exceeded its budget; continuing without skipping: predicate=1"},
		{`{"level":"warn","msg":"sparkwing: output withheld because secret declarations were unavailable (1 lines)"}`, "sparkwing: output withheld because secret declarations were unavailable (1 lines)"},
		{`{"ts":"2026-10-30T17:35:04Z","level":"info","msg":"deploy","attrs":{"Outcome":"accepted","deployment_id":"dep-42"}}`, "deploy: Outcome=accepted deployment_id=dep-42"},
		{`{"ts":"2026-10-30T17:35:04Z","level":"info","msg":"deploy","attrs":{"deployment":{"Outcome":"accepted","deployment_id":"dep-42"}}}`, "deploy: deployment=Outcome=accepted deployment_id=dep-42"},
		{`{"ts":"","level":"info","msg":"{\"level\":\"info\",\"msg\":\"application message\"}"}`, `{"level":"info","msg":"application message"}`},
		{`{"ts":"","event":"checkpoint","attrs":{"attempt":2}}`, "checkpoint: attempt=2"},
		{`{"ts":"2026-10-30T17:35:04Z","level":"info","attrs":{"answer":42}}`, "answer=42"},
		{`{"ts":"2026-10-30T17:35:04Z","level":"info"}`, ""},
		{`{"ts":"2026-10-30T17:35:04Z","level":"info","event":"exec_line"}`, ""},
		{`{"ts":"2026-10-30T17:35:04Z","level":"info","event":"exec_line","msg":"compiled"}`, "compiled"},
	} {
		for _, format := range []string{"plain", "pretty", "json"} {
			for _, search := range []bool{false, true} {
				var out bytes.Buffer
				if err := writeLogRecord(&out, jobLogRecord("r1", tc.line), format, search); err != nil {
					t.Fatal(err)
				}
				if format == "json" {
					var record controllerwire.LogRecord
					if err := json.NewDecoder(&out).Decode(&record); err != nil || record.Line != tc.line {
						t.Fatalf("JSON changed runner frame: %+v, %v", record, err)
					}
				} else {
					want := tc.want + "\n"
					if search {
						want = "r1/build#2:3: " + want
					} else if format == "pretty" {
						want = "build#2 | " + want
					}
					if out.String() != want {
						t.Errorf("%s search=%v: got %q, want %q", format, search, &out, want)
					}
				}
			}
		}
	}
}

func TestRunLogsReportsUnsealedSnapshotAfterDrainingPages(t *testing.T) {
	for _, format := range []string{"plain", "json"} {
		t.Run(format, func(t *testing.T) {
			calls := 0
			reader := fakeLogReader{read: func(_ context.Context, _ string, q controllerwire.LogQuery) (controllerwire.LogPage, error) {
				calls++
				if calls == 1 {
					return controllerwire.LogPage{Records: []controllerwire.LogRecord{jobLogRecord("r1", "$ emit output; echo EMIT_DONE")}, Truncated: true, NextCursor: "prefix"}, nil
				}
				if calls != 2 || q.Cursor != "prefix" {
					t.Fatalf("unexpected read %d: %+v", calls, q)
				}
				return controllerwire.LogPage{Records: []controllerwire.LogRecord{jobLogRecord("r1", "retained prefix")}, NextCursor: "awaiting-tail"}, nil
			}}
			var output, diagnostics bytes.Buffer
			err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "r1", "-o", format), reader, nil, &output, &diagnostics, func(context.Context, time.Duration) error {
				t.Fatal("snapshot read started following")
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "logs incomplete") || !strings.Contains(err.Error(), "--follow") || exitCodeFor(err) != 3 {
				t.Fatalf("unsealed snapshot succeeded silently: output=%q error=%v", output.String(), err)
			}
			if calls != 2 || !strings.Contains(output.String(), "retained prefix") {
				t.Fatalf("available pages were lost: calls=%d output=%q", calls, output.String())
			}
		})
	}
}

func TestRunLogsDrainsLostWriterOutputAndReportsIncomplete(t *testing.T) {
	reader := fakeLogReader{read: func(_ context.Context, _ string, q controllerwire.LogQuery) (controllerwire.LogPage, error) {
		if q.Cursor == "" {
			return controllerwire.LogPage{Records: []controllerwire.LogRecord{jobLogRecord("r1", "retained prefix")}, Truncated: true, NextCursor: "tail"}, nil
		}
		return controllerwire.LogPage{Complete: true, NextCursor: "done", Incomplete: []controllerwire.LogIncomplete{{Reason: "writer_lost"}}}, nil
	}}
	var output bytes.Buffer
	err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "r1", "--follow"), reader, nil, &output, &output, func(context.Context, time.Duration) error { t.Fatal("lost writer kept following"); return nil })
	if err == nil || !strings.Contains(err.Error(), "writer_lost") || exitCodeFor(err) != 3 || !strings.Contains(output.String(), "retained prefix") {
		t.Fatalf("output=%q error=%v", output.String(), err)
	}
}

func TestRunLogSearchPreservesMatchesFromIncompleteLogs(t *testing.T) {
	reader := fakeLogReader{search: func(context.Context, controllerwire.LogSearchQuery) (controllerwire.LogSearchPage, error) {
		return controllerwire.LogSearchPage{Matches: []controllerwire.LogRecord{jobLogRecord("r1", "retained match")}, Incomplete: []controllerwire.LogIncomplete{{Reason: "writer_lost"}}}, nil
	}}
	var output bytes.Buffer
	err := observeRunLogs(t.Context(), logInvocation(t, "grep", "--grep", "retained", "-o", "plain"), reader, nil, &output, &output, nil)
	if err == nil || !strings.Contains(err.Error(), "writer_lost") || exitCodeFor(err) != 3 || !strings.Contains(output.String(), "retained match") {
		t.Fatalf("output=%q error=%v", output.String(), err)
	}
}

func TestLocalFollowPollsFasterThanRemoteFollow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wait := localFollowWait(make(chan struct{}))
		start := time.Now()
		if err := wait(t.Context(), time.Second); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(start); waited != localFollowPoll {
			t.Fatalf("local follow waited %s, want %s", waited, localFollowPoll)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := wait(ctx, time.Second); err == nil {
			t.Fatal("a cancelled local follow kept waiting")
		}
	})
}

func TestLocalFollowReadsAtOnceWhenHostingEndsThenPollsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hosted := make(chan struct{})
		close(hosted)
		wait := localFollowWait(hosted)
		start := time.Now()
		if err := wait(t.Context(), time.Second); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(start); waited != 0 {
			t.Fatalf("first wait after hosting = %s; want an immediate read", waited)
		}
		start = time.Now()
		if err := wait(t.Context(), time.Second); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(start); waited != localFollowPoll {
			t.Fatalf("second wait = %s; want the normal poll, not a spin", waited)
		}
	})
}

func TestRunLogsKeeperDiagnosticsLeaveDefaultOutputUnchanged(t *testing.T) {
	diagnostic := jobLogRecord("r1", `{"ts":"2026-11-12T20:00:00Z","level":"debug","event":"lease_keeper","host_lease_keeper":true,"attrs":{"sequence":1}}`)
	ordinary := jobLogRecord("r1", `{"level":"info","event":"exec_line","msg":"42"}`)
	for _, format := range []string{"plain", "pretty", "json"} {
		var baseline, observed bytes.Buffer
		if err := writeLogRecord(&baseline, ordinary, format, false); err != nil {
			t.Fatal(err)
		}
		for _, record := range []controllerwire.LogRecord{diagnostic, ordinary, diagnostic} {
			if err := writeLogRecord(&observed, record, format, false); err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Equal(baseline.Bytes(), observed.Bytes()) {
			t.Fatalf("%s diagnostics changed human output: %q != %q", format, observed.String(), baseline.String())
		}
	}
	var out bytes.Buffer
	if err := writeLogRecord(&out, diagnostic, "json", true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "lease_keeper") {
		t.Fatal("JSON omitted diagnostic")
	}
}

func TestRunLogsHidesMaskedKeeperDiagnostic(t *testing.T) {
	record := jobLogRecord("r1", `{"level":"debug","event":"***","host_lease_keeper":true,"attrs":{"sequence":1}}`)
	for _, format := range []string{"plain", "pretty", "json"} {
		var out bytes.Buffer
		if err := writeLogRecord(&out, record, format, false); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Fatalf("masked diagnostic leaked into %s: %s", format, out.String())
		}
	}
}

func TestRunsLogsWithoutRunOrGrepNamesBothChoices(t *testing.T) {
	for args, want := range map[string]string{
		"runs logs": "pass --run <id> to read a run's logs, or search across runs with sparkwing runs grep --grep <pattern>; sparkwing runs list shows run IDs",
		"runs grep --run r1 --grep x --pipeline p": "--pipeline searches across runs; drop --run to use it",
		"runs grep --grep x --max-matches -1":      "--max-matches must be nonnegative",
	} {
		inv, err := clisurface.Parse("sparkwing", strings.Fields(args))
		if err == nil {
			_, err = parseRunLogs(inv)
		}
		var usage *clisurface.UsageError
		if !errors.As(err, &usage) || usage.Message != want {
			t.Errorf("%s: error %v, want %q", args, err, want)
		}
	}
}

func TestRunLogsTimingDiagnosticsLeaveDefaultOutputUnchanged(t *testing.T) {
	record := jobLogRecord("r1", `{"event":"***","host_request_timing":true,"attrs":{"operation":"nodehost.annotation","duration_ms":2000}}`)
	for _, format := range []string{"plain", "pretty", "json"} {
		var out bytes.Buffer
		if err := writeLogRecord(&out, record, format, false); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Errorf("timing diagnostic visible in %s: %s", format, &out)
		}
	}
	var out bytes.Buffer
	if err := writeLogRecord(&out, record, "json", true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "host_request_timing") {
		t.Fatal("JSON omitted host diagnostic")
	}
}

func TestRunFollowDiagnosticsRequireVerboseOrSearch(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		var out bytes.Buffer
		page := controllerwire.LogPage{Complete: true, Records: []controllerwire.LogRecord{
			jobLogRecord("r1", `{"level":"debug","event":"lease_keeper","host_lease_keeper":true}`),
			jobLogRecord("r1", `{"level":"info","event":"log","msg":"hello user"}`),
			{RunID: "r1", Event: "job_succeeded", JobID: "build"},
		}}
		body, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		options := client.EngineOptions{URL: "https://controller.example", HTTP: &http.Client{Transport: logRoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
		})}}
		if err := followControllerRunLogs(t.Context(), options, "r1", "json", &out, io.Discard, waitStatusPoll, verbose, false); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "lease_keeper") != verbose || !strings.Contains(out.String(), "hello user") || !strings.Contains(out.String(), "job_succeeded") {
			t.Fatalf("verbose=%v output=%s", verbose, &out)
		}
	}
}

func TestLocalRunVerboseReachesLogWriter(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		name := "default"
		if verbose {
			name = "verbose"
		}
		t.Run(name, func(t *testing.T) {
			page := controllerwire.LogPage{Complete: true, Records: []controllerwire.LogRecord{
				jobLogRecord("local-run", `{"event":"lease_keeper","host_lease_keeper":true}`),
				jobLogRecord("local-run", `{"event":"log","msg":"hello user"}`),
				{RunID: "local-run", Event: "job_succeeded", JobID: "build"},
			}}
			body, err := json.Marshal(page)
			if err != nil {
				t.Fatal(err)
			}
			transport := client.EngineOptions{URL: "https://controller.example", HTTP: &http.Client{Transport: logRoundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
			})}}
			var calls []string
			deps := localRuntimeFor(t, localTestAward(t), false, &calls)
			resolve := deps.resolve
			deps.resolve = func(ctx context.Context, options localRunOptions) (localRunRuntime, error) {
				runtime, err := resolve(ctx, options)
				runtime.follow = func(ctx context.Context, run, format string, out io.Writer, _ <-chan struct{}) error {
					return followControllerRunLogs(ctx, transport, run, format, out, io.Discard, nil, options.verbose, false)
				}
				return runtime, err
			}
			arguments := []string{"-o=json"}
			if verbose {
				arguments = append(arguments, "--verbose")
			}
			arguments = append(arguments, "--", "--password", "private-value")
			flags, args := parseRunFlagsArgs(arguments)
			var out bytes.Buffer
			if err := runLocalCommand(t.Context(), "ci", flags, args, &out, deps); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "lease_keeper") != verbose || !strings.Contains(out.String(), "hello user") || !strings.Contains(out.String(), "job_succeeded") {
				t.Fatalf("verbose=%v output=%s", verbose, &out)
			}
		})
	}
}

type fakeHeldLogReader struct {
	fakeLogReader
	hold func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error)
}

func (f fakeHeldLogReader) ReadHeldLogs(ctx context.Context, run string, q controllerwire.LogQuery) (controllerwire.LogPage, error) {
	return f.hold(ctx, run, q)
}

func TestAttachedLogFollowHoldsAfterConsecutiveIdlePagesAndResumesPollingOnOutput(t *testing.T) {
	polls, holds, waits := 0, 0, 0
	reader := fakeHeldLogReader{
		fakeLogReader: fakeLogReader{read: func(_ context.Context, _ string, q controllerwire.LogQuery) (controllerwire.LogPage, error) {
			polls++
			switch polls {
			case 1:
				return controllerwire.LogPage{NextCursor: "same"}, nil
			case 2, 3:
				if q.Cursor != "same" {
					t.Fatalf("idle cursor = %q", q.Cursor)
				}
				return controllerwire.LogPage{NextCursor: "same"}, nil
			case 4:
				if holds != 2 || q.Cursor != "new" {
					t.Fatalf("post-wake cursor = %q after %d holds", q.Cursor, holds)
				}
				return controllerwire.LogPage{Complete: true, NextCursor: "end"}, nil
			default:
				t.Fatalf("unexpected poll %d", polls)
				return controllerwire.LogPage{}, nil
			}
		}},
		hold: func(_ context.Context, _ string, q controllerwire.LogQuery) (controllerwire.LogPage, error) {
			holds++
			if polls != 3 || q.Cursor != "same" {
				t.Fatalf("held cursor = %q after %d polls", q.Cursor, polls)
			}
			if holds == 1 {
				return controllerwire.LogPage{NextCursor: "same", Held: true}, nil
			}
			return controllerwire.LogPage{NextCursor: "new", Held: true, Records: []controllerwire.LogRecord{jobLogRecord("run", "done")}}, nil
		},
	}
	var out bytes.Buffer
	err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "run", "--follow", "-o", "plain"), reader, nil, &out, io.Discard,
		func(context.Context, time.Duration) error { waits++; return nil })
	if err != nil || waits != 4 || polls != 4 || holds != 2 || out.String() != "done\n" {
		t.Fatalf("polls=%d holds=%d waits=%d output=%q err=%v", polls, holds, waits, out.String(), err)
	}
}

func TestAttachedLogFollowPollsNormallyWhenControllerAtHoldLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"), teststore.WithClock(time.Now))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := st.Close(); err != nil {
				t.Error(err)
			}
		})
		var run store.Run
		run.ID, run.Pipeline, run.Status = "run-limit", "fixture", "running"
		if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, run); err != nil {
			t.Fatal(err)
		}
		peer := capability.Subject{Kind: capability.SubjectLocal, ID: "local:fixture"}
		server := controller.New(st, nil).WithPeerIdentity(func(*http.Request) capability.Subject { return peer })
		handler := server.Handler()

		initialReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/runs/run-limit/logs", nil)
		initialReq.Header.Set("Accept", "application/json")
		initialReply := httptest.NewRecorder()
		handler.ServeHTTP(initialReply, initialReq)
		var firstPage controllerwire.LogPage
		if initialReply.Code != http.StatusOK || json.Unmarshal(initialReply.Body.Bytes(), &firstPage) != nil || firstPage.NextCursor == "" {
			t.Fatalf("initial log page = %d %s", initialReply.Code, initialReply.Body)
		}

		holdCtx, cancelHolds := context.WithCancel(t.Context())
		const callerHoldLimit = 8
		held := make([]chan *httptest.ResponseRecorder, 0, callerHoldLimit)
		defer func() {
			cancelHolds()
			for _, ans := range held {
				<-ans
			}
		}()
		for range callerHoldLimit {
			req := httptest.NewRequestWithContext(holdCtx, http.MethodGet, "/api/v1/runs/run-limit/logs?cursor="+url.QueryEscape(firstPage.NextCursor), nil)
			req.Header.Set("Accept", "application/json")
			req.Header.Set(localhostwire.LogWaitHeader, "5000")
			ans := make(chan *httptest.ResponseRecorder, 1)
			held = append(held, ans)
			go func() {
				reply := httptest.NewRecorder()
				handler.ServeHTTP(reply, req)
				ans <- reply
			}()
			synctest.Wait()
			select {
			case reply := <-ans:
				t.Fatalf("hold saturator returned early: %d %s", reply.Code, reply.Body)
			default:
			}
		}

		var pollTimes []time.Time
		waitRequests := 0
		options := client.EngineOptions{
			URL: "http://local",
			HTTP: &http.Client{Transport: logRoundTrip(func(req *http.Request) (*http.Response, error) {
				pollTimes = append(pollTimes, time.Now())
				reply := httptest.NewRecorder()
				handler.ServeHTTP(reply, req)
				if req.Header.Get(localhostwire.LogWaitHeader) != "" {
					waitRequests++
					if reply.Header().Get(localhostwire.LogHeldHeader) != "" {
						t.Errorf("declined hold carried %s=%q", localhostwire.LogHeldHeader, reply.Header().Get(localhostwire.LogHeldHeader))
					}
					if waitRequests == 2 {
						if err := teststore.SeedRunFinish(st, t.Context(), store.DefaultTeam, "run-limit", "success", ""); err != nil {
							t.Errorf("finish run: %v", err)
						}
					}
				}
				return reply.Result(), nil
			})},
		}
		followCtx, cancelFollow := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancelFollow()
		var out bytes.Buffer
		err = followControllerRunLogs(followCtx, options, "run-limit", "plain", &out, io.Discard, localFollowWait(nil), false, true)
		if err != nil {
			t.Fatalf("followControllerRunLogs: %v", err)
		}
		if waitRequests != 3 || len(pollTimes) != 6 {
			t.Fatalf("waitRequests=%d polls=%d, want 3 wait requests across 6 polls", waitRequests, len(pollTimes))
		}
		for i := 1; i < len(pollTimes); i++ {
			if gap := pollTimes[i].Sub(pollTimes[i-1]); gap != localFollowPoll {
				t.Fatalf("poll %d gap = %v, want %v", i, gap, localFollowPoll)
			}
		}
	})
}
