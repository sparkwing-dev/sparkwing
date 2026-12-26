package web

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/backend"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

type causeRecorder struct {
	*httptest.ResponseRecorder
	cause error
}

func (r *causeRecorder) ResponseError(err error) { r.cause = err }

func TestServerErrorsKeepTheirCauseOutOfTheBody(t *testing.T) {
	cause := errors.New("malformed row holding hunter2")
	b := &fakeBackend{
		getRun:      func(string) (*store.Run, error) { return nil, cause },
		listRuns:    func(store.RunFilter) ([]*store.Run, error) { return nil, cause },
		listNodes:   func(string) ([]*store.Node, error) { return nil, cause },
		readNodeLog: func(string, string, backend.ReadOpts) ([]byte, error) { return nil, cause },
		streamLog:   func(string, string) (io.ReadCloser, error) { return nil, cause },
	}
	for name, tc := range map[string]struct {
		serve  http.HandlerFunc
		status int
	}{
		"run read":     {EventsStreamHandler(b), http.StatusInternalServerError},
		"job logs":     {NodeLogsHandler(b), http.StatusInternalServerError},
		"completeness": {NodeLogCompletenessHandler(b), http.StatusInternalServerError},
		"log stream":   {NodeLogStreamHandler(b), http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			request.SetPathValue("id", "run-1")
			request.SetPathValue("node", "build")
			rec := &causeRecorder{ResponseRecorder: httptest.NewRecorder()}
			tc.serve(rec, request)
			if rec.Code != tc.status || strings.Contains(rec.Body.String(), "hunter2") || !strings.Contains(rec.Body.String(), "internal server error") {
				t.Fatalf("got status %d body %q, want a %d that hides its cause", rec.Code, rec.Body.String(), tc.status)
			}
			if !errors.Is(rec.cause, cause) {
				t.Fatalf("noted cause = %v, want %v", rec.cause, cause)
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
	if rec.Code != http.StatusOK || strings.Contains(body, "hunter2") || !strings.Contains(body, "could not be read") || !strings.Contains(body, "kept line") {
		t.Fatalf("got status %d body %q, want a marker for build and the log of test", rec.Code, body)
	}
	if !errors.Is(rec.cause, cause) {
		t.Fatalf("noted cause = %v, want %v", rec.cause, cause)
	}
}
