package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/backend"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type searchReply struct {
	Matches []struct {
		RunID   string `json:"run_id"`
		NodeID  string `json:"node_id"`
		Line    int    `json:"line"`
		Content string `json:"content"`
	} `json:"matches"`
	Results []struct {
		NodeID  string `json:"node_id"`
		Line    int    `json:"line"`
		Content string `json:"content"`
	} `json:"results"`
	Total       int               `json:"total"`
	SkippedLogs int               `json:"skipped_logs"`
	Truncated   bool              `json:"truncated"`
	NextCursor  map[string]string `json:"next_cursor"`
}

func searchFixture(logs map[string]string, runs ...string) *fakeBackend {
	return &fakeBackend{
		listRuns: func(f store.RunFilter) ([]*store.Run, error) {
			var out []*store.Run
			passed := f.AfterID == ""
			for _, id := range runs {
				if passed {
					out = append(out, &store.Run{RunSummary: runstate.RunSummary{ID: id}})
				}
				passed = passed || id == f.AfterID
			}
			return out, nil
		},
		listNodes: func(string) ([]*store.Node, error) {
			return []*store.Node{{NodeID: "first"}, {NodeID: "last"}}, nil
		},
		readNodeLog: func(run, node string, _ backend.ReadOpts) ([]byte, error) {
			body, ok := logs[run+"/"+node]
			if !ok {
				return nil, errors.New("log storage is unavailable")
			}
			return []byte(body), nil
		},
	}
}

func search(t *testing.T, handler http.HandlerFunc, query string) searchReply {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/search?q=needle&"+query, nil)
	r.SetPathValue("id", "run")
	handler(rec, r)
	var reply searchReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("search = %d %s: %v", rec.Code, rec.Body, err)
	}
	return reply
}

const needleLine = `{"msg":"needle"}` + "\n"

func TestRunsGrepNeverSkipsTheRestOfARunItsMatchLimitReached(t *testing.T) {
	b := searchFixture(map[string]string{
		"new/first": strings.Repeat(needleLine, 3), "new/last": needleLine, "old/first": needleLine, "old/last": "",
	}, "new", "old")
	page := search(t, RunsGrepHandler(b, SearchBounds{}), "max_matches=2")
	if len(page.Matches) != 3 || page.Matches[2].NodeID != "last" || page.Total != 4 || page.NextCursor["after_id"] != "new" {
		t.Fatalf("page = %+v, want two of three matches from first, one from last, and the next page after new", page)
	}
}

func TestRunsGrepLeavesARunItsBoundCutShortForTheNextPage(t *testing.T) {
	b := searchFixture(map[string]string{"new/first": needleLine, "new/last": needleLine, "old/first": needleLine, "old/last": needleLine}, "new", "old")
	handler := RunsGrepHandler(b, SearchBounds{MaxBytes: int64(3 * len(needleLine))})
	page := search(t, handler, "max_matches=0")
	if len(page.Matches) != 2 || page.SkippedLogs != 0 || page.NextCursor["after_id"] != "new" {
		t.Fatalf("first page = %+v, want all of new and old left for the next page", page)
	}
	page = search(t, handler, "max_matches=0&after_started_at=0&after_id=new")
	if len(page.Matches) != 2 || page.Matches[0].RunID != "old" || page.SkippedLogs != 0 || page.NextCursor != nil {
		t.Fatalf("second page = %+v, want all of old", page)
	}
}

func TestRunsGrepPassesARunTooLargeForOnePageAndCountsWhatItSkipped(t *testing.T) {
	b := searchFixture(map[string]string{"new/first": needleLine, "new/last": needleLine, "old/first": needleLine, "old/last": ""}, "new", "old")
	page := search(t, RunsGrepHandler(b, SearchBounds{MaxBytes: int64(len(needleLine))}), "max_matches=0")
	if len(page.Matches) != 1 || page.SkippedLogs != 1 || page.NextCursor["after_id"] != "new" {
		t.Fatalf("page = %+v, want one match, one log counted as skipped and the search still moving on", page)
	}
}

func TestLogSearchesCountLogsTheyCouldNotRead(t *testing.T) {
	b := searchFixture(map[string]string{"run/first": needleLine}, "run")
	across := search(t, RunsGrepHandler(b, SearchBounds{}), "")
	if len(across.Matches) != 1 || across.SkippedLogs != 1 || !across.Truncated {
		t.Errorf("search across runs = %+v, want one match and one skipped log", across)
	}
	within := search(t, RunLogsSearchHandler(b, SearchBounds{}), "")
	if len(within.Results) != 1 || within.SkippedLogs != 1 || !within.Truncated {
		t.Errorf("search within a run = %+v, want one match and one skipped log", within)
	}
	bounded := search(t, RunLogsSearchHandler(searchFixture(map[string]string{"run/first": needleLine, "run/last": needleLine}, "run"), SearchBounds{MaxBytes: int64(len(needleLine))}), "")
	if len(bounded.Results) != 1 || bounded.SkippedLogs != 1 || !bounded.Truncated {
		t.Errorf("bounded search within a run = %+v, want one match and one skipped log", bounded)
	}
}

func TestRunsGrepFailsWhenItCannotListARunsJobs(t *testing.T) {
	b := searchFixture(nil, "run")
	b.listNodes = func(string) ([]*store.Node, error) { return nil, errors.New("database is busy") }
	rec := httptest.NewRecorder()
	RunsGrepHandler(b, SearchBounds{})(rec, httptest.NewRequest(http.MethodGet, "/search?q=needle", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("search = %d %s, want a failure that can be retried from the same place", rec.Code, rec.Body)
	}
}

func TestLogSearchesReadLinesOfAnyLength(t *testing.T) {
	long := strings.Repeat("x", 5<<20) + "needle"
	b := searchFixture(map[string]string{"run/first": long + "\nneedle last\r\n", "run/last": ""}, "run")
	across := search(t, RunsGrepHandler(b, SearchBounds{}), "")
	if len(across.Matches) != 2 || across.SkippedLogs != 0 || across.Truncated {
		t.Errorf("search across runs = %d matches, %d skipped, want 2 and 0", len(across.Matches), across.SkippedLogs)
	} else if first, last := across.Matches[0], across.Matches[1]; first.Line != 1 || first.Content != long || last.Line != 2 || last.Content != "needle last" {
		t.Errorf("search across runs found lines %d and %d (%q), want the long line and the one after it", first.Line, last.Line, last.Content)
	}
	within := search(t, RunLogsSearchHandler(b, SearchBounds{}), "")
	if len(within.Results) != 2 || within.SkippedLogs != 0 || within.Truncated {
		t.Errorf("search within a run = %d matches, %d skipped, want 2 and 0", len(within.Results), within.SkippedLogs)
	} else if first, last := within.Results[0], within.Results[1]; first.Line != 1 || first.Content != long || last.Line != 2 || last.Content != "needle last" {
		t.Errorf("search within a run found lines %d and %d (%q), want the long line and the one after it", first.Line, last.Line, last.Content)
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/?grep=needle&line_numbers=1", nil)
	r.SetPathValue("id", "run")
	r.SetPathValue("node", "first")
	NodeLogsHandler(b)(rec, r)
	var got []numberedLogLine
	for dec := json.NewDecoder(rec.Body); dec.More(); {
		var line numberedLogLine
		if err := dec.Decode(&line); err != nil {
			t.Fatal(err)
		}
		got = append(got, line)
	}
	if len(got) != 2 || got[0] != (numberedLogLine{LineNo: 1, Line: long}) || got[1] != (numberedLogLine{LineNo: 2, Line: "needle last"}) {
		t.Errorf("numbered grep found %d lines, want the long line and the one after it", len(got))
	}
}

func TestLogSearchRefusesQueryValuesItCannotRead(t *testing.T) {
	b := searchFixture(map[string]string{"run/first": needleLine, "run/last": needleLine}, "run")
	refused := map[string]http.HandlerFunc{
		"since=7d":           RunsGrepHandler(b, SearchBounds{}),
		"since=-1h":          RunsGrepHandler(b, SearchBounds{}),
		"limit=ten":          RunsGrepHandler(b, SearchBounds{}),
		"max_matches=many":   RunsGrepHandler(b, SearchBounds{}),
		"max_matches=-1":     RunsGrepHandler(b, SearchBounds{}),
		"limit=0":            RunLogsSearchHandler(b, SearchBounds{}),
		"limit=five hundred": RunLogsSearchHandler(b, SearchBounds{}),
	}
	for query, handler := range refused {
		name, value, _ := strings.Cut(query, "=")
		r := httptest.NewRequest(http.MethodGet, "/search?q=needle&"+strings.ReplaceAll(query, " ", "+"), nil)
		r.SetPathValue("id", "run")
		rec := httptest.NewRecorder()
		handler(rec, r)
		var failure hosterr.Envelope
		if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil || failure.Error == nil {
			t.Errorf("search with %s = %d %s, want the error envelope: %v", query, rec.Code, rec.Body, err)
			continue
		}
		if want := fmt.Sprintf("invalid %s: %q; use ", name, value); rec.Code != http.StatusBadRequest || failure.Error.Code != apierr.BadRequest || !strings.HasPrefix(failure.Error.Message, want) {
			t.Errorf("search with %s = %d %s, want 400 bad_request starting %q", query, rec.Code, rec.Body, want)
		}
	}
	for _, query := range []string{"since=0s", "since=24h", "limit=1000000", "max_matches=0"} {
		if page := search(t, RunsGrepHandler(b, SearchBounds{}), query); len(page.Matches) == 0 {
			t.Errorf("search with %s found nothing", query)
		}
	}
}

func TestLogSearchDoesNotCountHostDiagnosticsTheLogPageHides(t *testing.T) {
	log := `{"event":"lease_keeper","host_lease_keeper":true,"attrs":{"note":"needle"}}` + "\n" +
		`{"event":"***","host_request_timing":true,"attrs":{"duration_ms":2000}}` + "\n" + needleLine
	b := searchFixture(map[string]string{"run/first": log, "run/last": ""}, "run")
	results := search(t, RunLogsSearchHandler(b, SearchBounds{}), "").Results
	if len(results) != 1 || results[0].Line != 1 || results[0].Content != "needle" {
		t.Errorf("run search = %+v, want the needle line at 1", results)
	}
	matches := search(t, RunsGrepHandler(b, SearchBounds{}), "").Matches
	if len(matches) != 1 || matches[0].Line != 1 || matches[0].Content != "needle" {
		t.Errorf("runs search = %+v, want the needle line at 1", matches)
	}
}
