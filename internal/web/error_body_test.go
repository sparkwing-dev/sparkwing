package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/apierrhttp"
	"github.com/sparkwing-dev/sparkwing/internal/backend"
	"github.com/sparkwing-dev/sparkwing/internal/storage"
	"github.com/sparkwing-dev/sparkwing/internal/storage/logseg"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type causeRecorder struct {
	*httptest.ResponseRecorder
	cause error
}

func (r *causeRecorder) ResponseError(err error) {
	if r.cause == nil {
		r.cause = err
	}
}

type unflushable struct{ rec *causeRecorder }

func (w unflushable) Header() http.Header         { return w.rec.Header() }
func (w unflushable) Write(b []byte) (int, error) { return w.rec.Write(b) }
func (w unflushable) WriteHeader(status int)      { w.rec.WriteHeader(status) }
func (w unflushable) ResponseError(err error)     { w.rec.ResponseError(err) }

type unreadableLogs struct {
	storage.LogStore
	cause error
}

func (l unreadableLogs) NodeLogCompleteness(context.Context, string, string) (logseg.Completeness, bool, error) {
	return logseg.Completeness{}, true, l.cause
}

type unreadableLogBackend struct {
	fakeBackend
	cause error
}

func (b *unreadableLogBackend) Unwrap() backend.Backend {
	return backend.NewStoreBackend(nil, unreadableLogs{cause: b.cause})
}

func serveRead(t *testing.T, ctx context.Context, serve http.HandlerFunc, query string, flushes bool) *causeRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/?"+query, nil)
	request.SetPathValue("id", "run-1")
	request.SetPathValue("node", "build")
	rec := &causeRecorder{ResponseRecorder: httptest.NewRecorder()}
	if flushes {
		serve(rec, request)
	} else {
		serve(unflushable{rec}, request)
	}
	return rec
}

type readCase struct {
	serve http.HandlerFunc
	query string
}

func failingReads(cause error) map[string]readCase {
	b := &fakeBackend{
		getRun:      func(string) (*store.Run, error) { return nil, cause },
		listRuns:    func(store.RunFilter) ([]*store.Run, error) { return nil, cause },
		listNodes:   func(string) ([]*store.Node, error) { return nil, cause },
		readNodeLog: func(string, string, backend.ReadOpts) ([]byte, error) { return nil, cause },
		streamLog:   func(string, string) (io.ReadCloser, error) { return nil, cause },
	}
	unreadable := &unreadableLogBackend{cause: cause, fakeBackend: fakeBackend{
		listNodes: func(string) ([]*store.Node, error) { return []*store.Node{{NodeID: "build"}}, nil },
	}}
	return map[string]readCase{
		"run read":      {EventsStreamHandler(b), ""},
		"run logs":      {RunLogsHandler(b), ""},
		"job logs":      {NodeLogsHandler(b), ""},
		"numbered grep": {NodeLogsHandler(b), "grep=x&line_numbers=1"},
		"run search":    {RunLogsSearchHandler(b, SearchBounds{}), "q=x"},
		"runs search":   {RunsGrepHandler(b, SearchBounds{}), "q=x"},
		"completeness":  {NodeLogCompletenessHandler(b), ""},
		"log stream":    {NodeLogStreamHandler(b), ""},
		"log verdict":   {NodeLogCompletenessHandler(unreadable), ""},
	}
}

func TestServerErrorsKeepTheirCauseOutOfTheBody(t *testing.T) {
	const envelope = `{"error":{"code":"internal","message":"internal server error"}}` + "\n"
	cause := errors.New("malformed row holding hunter2")
	for name, tc := range failingReads(cause) {
		t.Run(name, func(t *testing.T) {
			rec := serveRead(t, t.Context(), tc.serve, tc.query, true)
			if body := rec.Body.String(); rec.Code != http.StatusInternalServerError || body != envelope {
				t.Fatalf("got status %d body %q, want a 500 with body %q", rec.Code, body, envelope)
			}
			if !errors.Is(rec.cause, cause) {
				t.Fatalf("noted cause = %v, want %v", rec.cause, cause)
			}
		})
	}
}

func TestALogReadThatMaySucceedLaterAsksForARetry(t *testing.T) {
	for name, cause := range map[string]error{
		"controller stopping": context.Canceled,
		"store busy":          teststore.SQLiteBusyError(t),
	} {
		ctx, stop := context.WithCancelCause(t.Context())
		stopping := errors.Is(cause, context.Canceled)
		if stopping {
			stop(apierrhttp.ErrStoppedRetryable)
		}
		for route, tc := range failingReads(cause) {
			t.Run(name+"/"+route, func(t *testing.T) {
				rec := serveRead(t, ctx, tc.serve, tc.query, true)
				requireRetryableUnavailable(t, rec.ResponseRecorder)
				if errors.Is(rec.cause, apierrhttp.ErrStoppedRetryable) != stopping {
					t.Fatalf("noted cause = %v; a stop must be marked retryable or the client gets a 499", rec.cause)
				}
			})
		}
		stop(nil)
	}
}

func TestAReadItsClientLeftIsNotMarkedForARetry(t *testing.T) {
	ctx, leave := context.WithCancel(t.Context())
	leave()
	for route, tc := range failingReads(context.Canceled) {
		t.Run(route, func(t *testing.T) {
			rec := serveRead(t, ctx, tc.serve, tc.query, true)
			if !errors.Is(rec.cause, context.Canceled) || errors.Is(rec.cause, apierrhttp.ErrStoppedRetryable) {
				t.Fatalf("noted cause = %v, want the cancellation without a retry mark", rec.cause)
			}
		})
	}
}

func TestStreamsAnswerAnEnvelopeWhenTheConnectionCannotFlush(t *testing.T) {
	b := &fakeBackend{streamLog: func(string, string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }}
	for name, serve := range map[string]http.HandlerFunc{
		"log stream":    NodeLogStreamHandler(b),
		"events stream": EventsStreamHandler(b),
	} {
		t.Run(name, func(t *testing.T) {
			rec := serveRead(t, t.Context(), serve, "", false)
			if body := rec.Body.String(); rec.Code != http.StatusInternalServerError || body != `{"error":{"code":"internal","message":"internal server error"}}`+"\n" {
				t.Fatalf("got status %d body %q, want a 500 envelope", rec.Code, body)
			}
			if rec.cause == nil || rec.cause.Error() != "streaming not supported" {
				t.Fatalf("noted cause = %v, want streaming not supported", rec.cause)
			}
		})
	}
}

func TestRefusedReadsAnswerAnEnvelope(t *testing.T) {
	b := &fakeBackend{
		getRun:    func(string) (*store.Run, error) { return nil, store.ErrNotFound },
		listNodes: func(string) ([]*store.Node, error) { return []*store.Node{{NodeID: "test"}}, nil },
		streamLog: func(string, string) (io.ReadCloser, error) {
			return nil, fmt.Errorf("%w: cursor names another job", storage.ErrBadCursor)
		},
	}
	for name, tc := range map[string]struct {
		serve   http.HandlerFunc
		query   string
		status  int
		code    apierr.Code
		message string
	}{
		"log stream cursor":      {NodeLogStreamHandler(b), "", http.StatusBadRequest, apierr.BadRequest, storage.ErrBadCursor.Error() + ": cursor names another job"},
		"job log filter":         {NodeLogsHandler(b), "tail=x", http.StatusBadRequest, apierr.BadRequest, `invalid tail: "x"`},
		"run search pattern":     {RunLogsSearchHandler(b, SearchBounds{}), "", http.StatusBadRequest, apierr.BadRequest, "q is required"},
		"runs search pattern":    {RunsGrepHandler(b, SearchBounds{}), "", http.StatusBadRequest, apierr.BadRequest, "q is required"},
		"runs search sha":        {RunsGrepHandler(b, SearchBounds{}), "q=x&sha=xyz", http.StatusBadRequest, apierr.BadRequest, "sha must be a hexadecimal prefix"},
		"runs search cursor":     {RunsGrepHandler(b, SearchBounds{}), "q=x&after_id=run-1", http.StatusBadRequest, apierr.BadRequest, "after_id needs a numeric after_started_at"},
		"events of missing run":  {EventsStreamHandler(b), "", http.StatusNotFound, apierr.NotFound, "run not found"},
		"missing job's log read": {NodeLogCompletenessHandler(b), "", http.StatusNotFound, apierr.NotFound, "job build not found in run run-1"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := serveRead(t, t.Context(), tc.serve, tc.query, true)
			var want strings.Builder
			if err := hosterr.WriteJSON(&want, &apierr.Error{Code: tc.code, Message: tc.message}); err != nil {
				t.Fatal(err)
			}
			if contentType := rec.Header().Get("Content-Type"); rec.Code != tc.status || rec.Body.String() != want.String() || contentType != "application/json" {
				t.Fatalf("got status %d %s body %q, want a %d with body %q", rec.Code, contentType, rec.Body.String(), tc.status, want.String())
			}
		})
	}
}

func TestWholeRunLogsMarkAnUnreadableJobWithoutItsCause(t *testing.T) {
	cause := errors.New("malformed row holding hunter2")
	b := &fakeBackend{
		listNodes: func(string) ([]*store.Node, error) {
			return []*store.Node{{NodeID: "build"}, {NodeID: "test"}}, nil
		},
		readNodeLog: func(_, node string, _ backend.ReadOpts) ([]byte, error) {
			if node == "build" {
				return nil, cause
			}
			return []byte("kept line\n"), nil
		},
	}
	rec := &causeRecorder{ResponseRecorder: httptest.NewRecorder()}
	serveLogs(b, rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?format=raw", nil), "run-1", "")
	body := rec.Body.String()
	if want := "=== build () ===\n(error: this job's log could not be read)\n\n=== test () ===\nkept line\n"; rec.Code != http.StatusOK || body != want {
		t.Fatalf("got status %d body %q, want a marker for build and the log of test", rec.Code, body)
	}
	if !errors.Is(rec.cause, cause) {
		t.Fatalf("noted cause = %v, want %v", rec.cause, cause)
	}
}
