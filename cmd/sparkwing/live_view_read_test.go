package main

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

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
		show func(t *testing.T, out *bytes.Buffer) string
	}{
		{"runs logs", func(t *testing.T, out *bytes.Buffer) string {
			var diagnostics bytes.Buffer
			if err := observeRunLogs(t.Context(), logInvocation(t, "logs", "--run", "2", "-o", "pretty"), reader, reader, out, &diagnostics, nil); err != nil {
				t.Fatal(err)
			}
			return diagnostics.String()
		}},
		{"foreground run", func(t *testing.T, out *bytes.Buffer) string {
			return captureStderr(t, func() {
				if err := foregroundRunCompletion(t.Context(), reader, "run-1", "failed", "pretty", out); exitCodeFor(err) != 1 {
					t.Errorf("completion = %v, want exit 1", err)
				}
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			diagnostics := tc.show(t, &out)
			if !strings.HasPrefix(out.String(), "\ntest failed:\n") {
				t.Errorf("failure block = %q, want the failed job", &out)
			}
			if want := "warning: could not read the run's steps: steps read refused; the failure names the job only\n"; diagnostics != want {
				t.Errorf("diagnostics = %q, want %q", diagnostics, want)
			}
		})
	}
}
