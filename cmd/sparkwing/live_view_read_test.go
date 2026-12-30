package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type queueOutageReader struct {
	*admissionLogReader
}

func (r queueOutageReader) ReadQueue(ctx context.Context) (wingwire.QueueState, error) {
	state, _ := r.admissionLogReader.ReadQueue(ctx)
	if r.reads == 3 {
		return state, nil
	}
	return wingwire.QueueState{}, errors.New("queue read refused")
}

func TestFollowedLogsReportEachQueueOutageOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fixture, record := admissionLogFixture()
		reader := queueOutageReader{fixture}
		polls := 0
		reader.read = func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
			polls++
			page := controllerwire.LogPage{NextCursor: strconv.Itoa(polls), Complete: polls == 300}
			if polls == 1 {
				page.Records = []controllerwire.LogRecord{record}
			}
			return page, nil
		}
		var out, diagnostics bytes.Buffer
		if err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "412", "--follow", "-o", "plain"), reader, nil, &out, &diagnostics, nil); err != nil {
			t.Fatal(err)
		}
		if reader.reads != 4 {
			t.Fatalf("queue reads = %d, want two failures, a success and a failure", reader.reads)
		}
		if want := strings.Repeat("warning: could not read the queue: queue read refused; the wait shown is the last one known\n", 2); diagnostics.String() != want {
			t.Errorf("diagnostics = %q, want %q", &diagnostics, want)
		}
		if strings.Contains(out.String(), "refused") || !strings.Contains(out.String(), "needs 8 cores") {
			t.Errorf("standard output = %q, want only the wait", &out)
		}
	})
}

func TestFollowedForegroundRunReportsAQueueOutage(t *testing.T) {
	_, record := admissionLogFixture()
	pages := []controllerwire.LogPage{
		{Records: []controllerwire.LogRecord{record}, NextCursor: "1"},
		{NextCursor: "2", Complete: true},
	}
	options := client.EngineOptions{URL: "https://controller.example", HTTP: &http.Client{Transport: logRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/v1/queue" {
			return nil, errors.New("queue read refused")
		}
		body, err := json.Marshal(pages[0])
		pages = pages[1:]
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, err
	})}}
	var out, diagnostics bytes.Buffer
	if err := followControllerRunLogs(t.Context(), options, record.RunID, "plain", &out, &diagnostics, func(context.Context, time.Duration) error { return nil }, false, false); err != nil {
		t.Fatal(err)
	}
	if got := diagnostics.String(); strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "warning: could not read the queue: ") || !strings.Contains(got, "queue read refused") {
		t.Errorf("diagnostics = %q, want one queue warning with the cause", got)
	}
}

func TestInterruptedFailureBlockDoesNotReportTheStepsRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	reader := failedStepsReader{streamTestReader{detail: failedShipDetail()}}
	var out, diagnostics bytes.Buffer
	if err := foregroundRunCompletion(ctx, reader, "run-1", "failed", "pretty", &out, &diagnostics); exitCodeFor(err) != 1 || diagnostics.Len() != 0 {
		t.Fatalf("completion = %v, diagnostics = %q, want exit 1 and no warning", err, &diagnostics)
	}
}

type failedStepsReader struct {
	streamTestReader
}

func (failedStepsReader) ReadSteps(context.Context, string) (controllerwire.RunSteps, error) {
	return controllerwire.RunSteps{}, errors.New("steps read refused")
}

func TestFailureBlockSaysWhenStepsCannotBeRead(t *testing.T) {
	reader := failedStepsReader{streamTestReader{detail: failedShipDetail()}}
	reader.read = func(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error) {
		return controllerwire.LogPage{Complete: true}, nil
	}
	for _, tc := range []struct {
		name string
		show func(out, diagnostics io.Writer) error
		code int
	}{
		{"runs logs", func(out, diagnostics io.Writer) error {
			return observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "2", "-o", "pretty"), reader, reader, out, diagnostics, nil)
		}, 0},
		{"foreground run", func(out, diagnostics io.Writer) error {
			return foregroundRunCompletion(t.Context(), reader, "run-1", "failed", "pretty", out, diagnostics)
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			if err := tc.show(&out, &diagnostics); exitCodeFor(err) != tc.code {
				t.Errorf("exit = %d, want %d: %v", exitCodeFor(err), tc.code, err)
			}
			if !strings.HasPrefix(out.String(), "\ntest failed:\n") {
				t.Errorf("failure block = %q, want the failed job", &out)
			}
			if want := "warning: could not read the run's steps: steps read refused; the failure names the job only\n"; diagnostics.String() != want {
				t.Errorf("diagnostics = %q, want %q", &diagnostics, want)
			}
			out.Reset()
			if err := tc.show(&out, failingLocalWriter{}); exitCodeFor(err) != tc.code || !strings.HasPrefix(out.String(), "\ntest failed:\n") {
				t.Errorf("unwritable diagnostics = %v with output %q, want the failed job and exit %d", err, &out, tc.code)
			}
		})
	}
}
