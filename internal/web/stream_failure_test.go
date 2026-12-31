package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/backend"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestStreamsNoteWhyABackendReadEndedThem(t *testing.T) {
	broken := errors.New("log store is unavailable")
	refused := &apierr.Error{Code: hosterr.Forbidden, Message: "reader lost access"}
	gone, leave := context.WithCancel(t.Context())
	leave()
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want string
	}{
		"read failure":       {t.Context(), broken, broken.Error()},
		"end of log":         {t.Context(), io.EOF, ""},
		"reader lost access": {t.Context(), refused, ""},
		"reader left":        {gone, context.Canceled, ""},
	} {
		events := &fakeBackend{
			getRun: func(string) (*store.Run, error) {
				return &store.Run{RunSummary: runstate.RunSummary{ID: "run-1", Status: "running"}}, nil
			},
			listEvents: func(string, int64, int) ([]store.Event, error) { return nil, tc.err },
		}
		logs := &streamBackend{stream: func(context.Context, string, string) (io.ReadCloser, error) {
			return io.NopCloser(io.MultiReader(strings.NewReader("data: line\n\n"), iotest.ErrReader(tc.err))), nil
		}}
		for stream, serve := range map[string]func(http.ResponseWriter, *http.Request){
			"events":     func(w http.ResponseWriter, r *http.Request) { serveEventsStream(events, w, r, "run-1") },
			"raw log":    func(w http.ResponseWriter, r *http.Request) { serveLogStream(logs, w, r, "run-1", "build") },
			"pretty log": func(w http.ResponseWriter, r *http.Request) { serveLogStream(logs, w, r, "run-1", "build") },
		} {
			t.Run(stream+"/"+name, func(t *testing.T) {
				target := "/stream?format=raw"
				if stream == "pretty log" {
					target = "/stream?format=plain"
				}
				rec := &causeRecorder{ResponseRecorder: httptest.NewRecorder()}
				serve(rec, httptest.NewRequestWithContext(tc.ctx, http.MethodGet, target, nil))
				if (tc.want == "") != (rec.cause == nil) || rec.cause != nil && !strings.Contains(rec.cause.Error(), tc.want) {
					t.Fatalf("noted %v, want %q", rec.cause, tc.want)
				}
				if strings.Contains(rec.Body.String(), broken.Error()) {
					t.Fatalf("the reader was sent the cause: %s", rec.Body)
				}
			})
		}
	}
}

type unreachableReader struct {
	*causeRecorder
	write, flush error
}

func (r unreachableReader) Write(p []byte) (int, error) { return len(p), r.write }

func (r unreachableReader) FlushError() error { return r.flush }

func TestLogStreamsDoNotNoteAFailedWriteToTheReader(t *testing.T) {
	reset := errors.New("connection reset")
	for _, format := range []string{"raw", "plain"} {
		for name, reader := range map[string]unreachableReader{"write": {write: reset}, "flush": {flush: reset}} {
			t.Run(format+"/"+name, func(t *testing.T) {
				logs := &streamBackend{stream: func(context.Context, string, string) (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader("data: line\n\n")), nil
				}}
				reader.causeRecorder = &causeRecorder{ResponseRecorder: httptest.NewRecorder()}
				serveLogStream(logs, reader, httptest.NewRequest(http.MethodGet, "/stream?format="+format, nil), "run-1", "build")
				if reader.cause != nil {
					t.Fatalf("noted %v for a reader who could not be reached", reader.cause)
				}
			})
		}
	}
}

func TestRunsGrepNotesEveryFailedReadInOneCause(t *testing.T) {
	b := searchFixture(map[string]string{"new/first": needleLine, "old/first": needleLine}, "new", "old")
	run := func() *causeRecorder {
		rec := &causeRecorder{ResponseRecorder: httptest.NewRecorder()}
		RunsGrepHandler(b, SearchBounds{})(rec, httptest.NewRequest(http.MethodGet, "/search?q=needle&max_matches=0", nil))
		return rec
	}
	if rec := run(); rec.Code != http.StatusOK || rec.cause == nil || rec.cause.Error() != "search: 2 reads failed, starting with the log of run new job last: log storage is unavailable" {
		t.Fatalf("search over unreadable logs = %d, noted %v", rec.Code, rec.cause)
	}
	list := b.listNodes
	b.listNodes = func(run string) ([]*store.Node, error) {
		if run == "old" {
			return nil, errors.New("job table is unavailable")
		}
		return list(run)
	}
	b.readNodeLog = func(string, string, backend.ReadOpts) ([]byte, error) { return []byte(needleLine), nil }
	if rec := run(); rec.Code != http.StatusOK || rec.cause == nil || rec.cause.Error() != "search: 1 reads failed, starting with the jobs of run old: job table is unavailable" {
		t.Fatalf("search over an unreadable run = %d, noted %v", rec.Code, rec.cause)
	}
}
