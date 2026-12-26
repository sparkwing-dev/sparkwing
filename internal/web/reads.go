package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/api"
	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/apierrhttp"
	"github.com/sparkwing-dev/sparkwing/internal/backend"
	"github.com/sparkwing-dev/sparkwing/internal/storage"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/streamhttp"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func serveLogStream(b backend.Backend, w http.ResponseWriter, r *http.Request, runID, nodeID string) {
	// safety: an EventSource keeps the URL it opened with and sends its newest progress as Last-Event-ID, so that
	// header wins over a cursor in the query.
	cursor := r.Header.Get("Last-Event-ID")
	if cursor == "" {
		cursor = r.URL.Query().Get("cursor")
	}
	body, err := b.StreamNodeLog(storage.WithLogCursor(r.Context(), cursor), runID, nodeID)
	if errors.Is(err, storage.ErrBadCursor) {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if body == nil {
		w.WriteHeader(http.StatusNotImplemented)
		return
	}
	defer body.Close()

	_, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming not supported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	out, err := streamhttp.NewWriter(w, 30*time.Second)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusOK)

	format := negotiateLogFormat(r)
	if format == formatRaw {
		buf := make([]byte, 4096)
		for {
			n, err := body.Read(buf)
			if n > 0 {
				if _, werr := out.Write(buf[:n]); werr != nil {
					return
				}
				if err := out.Flush(); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}

	streamPrettySSE(body, out, out.Flush, format)
}

func serveEventsStream(b backend.Backend, w http.ResponseWriter, r *http.Request, runID string) {
	_, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming not supported"))
		return
	}

	run, err := b.GetRun(r.Context(), runID)
	if err != nil {
		writeRunReadErr(w, r, err)
		return
	}

	afterSeq := parseLastEventID(r.Header.Get("Last-Event-ID"))

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	out, err := streamhttp.NewWriter(w, 30*time.Second)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusOK)

	if _, err := out.Write([]byte(": open\n\n")); err != nil {
		return
	}
	if err := out.Flush(); err != nil {
		return
	}

	ctx := r.Context()
	const (
		pollInterval    = 250 * time.Millisecond
		pageSize        = 500
		runStatusEveryN = 8
		heartbeatEvery  = 20 * time.Second
	)
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	tick := 0
	lastHB := time.Now()
	terminal := isRunTerminal(run.Status)

	for {
		events, err := b.ListEventsAfter(ctx, runID, afterSeq, pageSize)
		if err != nil {
			return
		}
		events = api.PublicEvents(events)
		for _, ev := range events {
			if !writeEventSSE(out, ev) {
				return
			}
			afterSeq = ev.Seq
		}
		if len(events) > 0 {
			if err := out.Flush(); err != nil {
				return
			}
			lastHB = time.Now()
		}

		if terminal && len(events) == 0 {
			if _, err := out.Write([]byte("event: stream_end\ndata: {}\n\n")); err != nil {
				return
			}
			if err := out.Flush(); err != nil {
				return
			}
			return
		}

		if time.Since(lastHB) >= heartbeatEvery {
			if _, werr := out.Write([]byte(": keepalive\n\n")); werr != nil {
				return
			}
			if err := out.Flush(); err != nil {
				return
			}
			lastHB = time.Now()
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		tick++
		if tick%runStatusEveryN == 0 && !terminal {
			if fresh, rerr := b.GetRun(ctx, runID); rerr == nil && fresh != nil {
				terminal = isRunTerminal(fresh.Status)
			}
		}
	}
}

var (
	errRunStoreBusy   = &apierr.Error{Code: hosterr.Unavailable, Message: "the run store is busy; retry the request", Details: map[string]any{"retry_after_ms": 1000}}
	errRunReadStopped = &apierr.Error{Code: hosterr.Unavailable, Message: "the controller stopped before answering; retry the request", Details: map[string]any{"retry_after_ms": 1000}}
)

// safety: the answer is chosen from the error alone, and the cause goes to the request's masked diagnostic, never a
// log line of its own, because a store error can quote stored values. A stopping controller cancels the read while the
// client is still connected, so a cancelled read still answers a retryable 503; a real store error answers 500 even
// when a cancel races it.
func writeRunReadErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case store.IsRetryableErr(err):
		apierrhttp.NoteResponseError(w, err)
		writeFailure(w, errRunStoreBusy)
	case errors.Is(err, context.Canceled):
		apierrhttp.NoteResponseError(w, errors.Join(apierrhttp.ErrStoppedRetryable, err))
		writeFailure(w, errRunReadStopped)
	default:
		writeErr(w, http.StatusInternalServerError, err)
	}
}

func writeFailure(w http.ResponseWriter, failure *apierr.Error) {
	// safety: the status is already sent, so a client that went away mid-body is the only failure left to see.
	if err := apierrhttp.Write(w, failure); err != nil {
		return
	}
}

func parseLastEventID(h string) int64 {
	if h == "" {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(h), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func isRunTerminal(status string) bool {
	switch status {
	case "success", "failed", "cancelled":
		return true
	}
	return false
}

func writeEventSSE(w io.Writer, ev store.Event) bool {
	type wire struct {
		RunID   string          `json:"run_id"`
		Seq     int64           `json:"seq"`
		NodeID  string          `json:"node_id,omitempty"`
		Kind    string          `json:"kind"`
		TS      time.Time       `json:"ts"`
		Payload json.RawMessage `json:"payload,omitempty"`
	}
	body, err := json.Marshal(wire{
		RunID:   ev.RunID,
		Seq:     ev.Seq,
		NodeID:  ev.NodeID,
		Kind:    ev.Kind,
		TS:      ev.TS,
		Payload: ev.Payload,
	})
	if err != nil {
		return false
	}
	frame := fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Kind, body)
	_, werr := w.Write([]byte(frame))
	return werr == nil
}

func serveLogs(b backend.Backend, w http.ResponseWriter, r *http.Request, runID, nodeID string) {
	format := negotiateLogFormat(r)
	w.Header().Set("Content-Type", contentTypeFor(format))
	if nodeID != "" {
		filter, numbered, maxMatches, err := parseNodeLogFilter(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if numbered {
			serveNumberedGrep(b, w, r, runID, nodeID, filter.Grep, maxMatches)
			return
		}
		content, err := b.ReadNodeLog(r.Context(), runID, nodeID, filter)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if len(content) == 0 {
			return
		}
		if format == formatRaw {
			_, _ = w.Write(content)
			return
		}
		renderJSONL(content, w, format)
		return
	}

	nodes, err := b.ListNodes(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	for i, n := range nodes {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "=== %s (%s) ===\n", n.NodeID, n.Outcome)
		content, err := b.ReadNodeLog(r.Context(), runID, n.NodeID, backend.ReadOpts{})
		if err != nil {
			apierrhttp.NoteResponseError(w, fmt.Errorf("read log of job %s: %w", n.NodeID, err))
			fmt.Fprintln(w, "(error: this job's log could not be read)")
			continue
		}
		if format == formatRaw {
			_, _ = w.Write(content)
			continue
		}
		renderJSONL(content, w, format)
	}
}

func parseNodeLogFilter(r *http.Request) (backend.ReadOpts, bool, int, error) {
	q := r.URL.Query()
	f := backend.ReadOpts{Lines: q.Get("lines"), Grep: q.Get("grep")}
	for name, into := range map[string]*int{"tail": &f.Tail, "head": &f.Head} {
		if raw := q.Get(name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				return f, false, 0, fmt.Errorf("invalid %s: %q", name, raw)
			}
			*into = n
		}
	}
	numbered := q.Get("line_numbers") != ""
	if numbered && (q.Get("line_numbers") != "1" || f.Grep == "" || f.Lines != "" || f.Tail != 0 || f.Head != 0) {
		return f, false, 0, errors.New("line_numbers requires grep without other line filters")
	}
	maxMatches := 0
	if raw := q.Get("max_matches"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || !numbered {
			return f, false, 0, fmt.Errorf("invalid max_matches: %q", raw)
		}
		maxMatches = n
	}
	return f, numbered, maxMatches, nil
}

// numberedLogLine is one line a numbered grep matched, with its 1-based
// position in the node's whole log.
type numberedLogLine struct {
	LineNo int    `json:"line_no"`
	Line   string `json:"line"`
}

func serveNumberedGrep(b backend.Backend, w http.ResponseWriter, r *http.Request, runID, nodeID, pattern string, maxMatches int) {
	content, err := b.ReadNodeLog(r.Context(), runID, nodeID, backend.ReadOpts{})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", mediaTypeNDJSON+"; charset=utf-8")
	enc := json.NewEncoder(w)
	sc := bufio.NewScanner(bytes.NewReader(content))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	found := 0
	for lineNo := 1; sc.Scan(); lineNo++ {
		if !strings.Contains(sc.Text(), pattern) {
			continue
		}
		if enc.Encode(numberedLogLine{LineNo: lineNo, Line: sc.Text()}) != nil {
			return
		}
		if found++; maxMatches > 0 && found >= maxMatches {
			return
		}
	}
}

// RunLogsHandler serves every node log of the run named by the {id} path value.
func RunLogsHandler(b backend.Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveLogs(b, w, r, r.PathValue("id"), "")
	}
}

type displayLine struct {
	body string
	step string
	show bool
}

func displayBodyForLogLine(raw string) (string, bool) {
	d := parseDisplayLine(raw)
	return d.body, d.show
}

func parseDisplayLine(raw string) displayLine {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed[0] != '{' {
		return displayLine{body: raw, show: true}
	}
	var rec struct {
		Event string                 `json:"event"`
		Msg   string                 `json:"msg"`
		Level string                 `json:"level"`
		Step  string                 `json:"step"`
		Attrs map[string]interface{} `json:"attrs,omitempty"`
	}
	if err := json.Unmarshal([]byte(trimmed), &rec); err != nil {
		return displayLine{body: raw, show: true}
	}
	switch rec.Event {
	case "node_start", "step_start", "step_end", "node_end", "run_summary":
		return displayLine{show: false}
	case "step_skipped":
		reason, _ := rec.Attrs["reason"].(string)
		if reason != "" {
			return displayLine{body: "[skipped: " + reason + "]", step: rec.Step, show: true}
		}
		return displayLine{body: "[skipped]", step: rec.Step, show: true}
	}
	if rec.Msg != "" {
		return displayLine{body: rec.Msg, step: rec.Step, show: true}
	}
	if len(rec.Attrs) > 0 {
		attrBytes, err := json.Marshal(rec.Attrs)
		if err != nil {
			return displayLine{body: raw, show: true}
		}
		return displayLine{body: string(attrBytes), step: rec.Step, show: true}
	}
	return displayLine{body: "", step: rec.Step, show: true}
}

// SearchBounds caps the work one log search may do. A zero field leaves
// that bound off.
type SearchBounds struct {
	// MaxBytes caps the log bytes one search reads.
	MaxBytes int64
	// Timeout caps how long one search scans.
	Timeout time.Duration
}

type searchBudget struct {
	maxBytes int64
	read     atomic.Int64
	stopped  atomic.Pointer[string]
}

// safety: a search past its byte bound stops reading and names the bound in its reply, so a partial result never
// reads as the whole one.
func (s *searchBudget) spend(n int) bool {
	if s.maxBytes > 0 && s.read.Add(int64(n)) > s.maxBytes {
		s.stop(fmt.Sprintf("the search stopped after reading %d bytes of logs", s.maxBytes))
		return false
	}
	return true
}

func (s *searchBudget) stop(reason string) { s.stopped.CompareAndSwap(nil, &reason) }

func (s *searchBudget) reason(ctx context.Context, timeout time.Duration) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.stop(fmt.Sprintf("the search stopped after %s", timeout))
	}
	if r := s.stopped.Load(); r != nil {
		return *r
	}
	return ""
}

// RunLogsSearchHandler searches the run named by {id} for the q query
// value, within bounds.
func RunLogsSearchHandler(b backend.Backend, bounds SearchBounds) http.HandlerFunc {
	type match struct {
		NodeID  string `json:"node_id"`
		Line    int    `json:"line"`
		Content string `json:"content"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		runID := r.PathValue("id")
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			writeErr(w, http.StatusBadRequest, errors.New("q is required"))
			return
		}
		limit := 500
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				limit = n
			}
		}
		if limit > 5000 {
			limit = 5000
		}
		needle := strings.ToLower(q)
		nodes, err := b.ListNodes(r.Context(), runID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		// perf: fan out per-node reads; each ReadNodeLog is an independent storage read.
		type nodeResult struct {
			matches   []match
			count     int
			order     int
			truncated bool
		}
		const fanout = 8
		sem := make(chan struct{}, fanout)
		results := make([]nodeResult, len(nodes))
		var wg sync.WaitGroup
		ctx := r.Context()
		if bounds.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, bounds.Timeout)
			defer cancel()
		}
		budget := &searchBudget{maxBytes: bounds.MaxBytes}
		for i, n := range nodes {
			wg.Add(1)
			sem <- struct{}{}
			go func(ctx context.Context, i int, nodeID string) {
				defer wg.Done()
				defer func() { <-sem }()
				if ctx.Err() != nil || budget.stopped.Load() != nil {
					return
				}
				content, err := b.ReadNodeLog(ctx, runID, nodeID, backend.ReadOpts{})
				if err != nil || len(content) == 0 || !budget.spend(len(content)) {
					return
				}
				sc := bufio.NewScanner(bytes.NewReader(content))
				sc.Buffer(make([]byte, 1<<16), 1<<20)
				displayLine := 0
				local := nodeResult{order: i}
				for sc.Scan() {
					raw := sc.Text()
					body, ok := displayBodyForLogLine(raw)
					if !ok {
						continue
					}
					displayLine++
					if !strings.Contains(strings.ToLower(body), needle) {
						continue
					}
					local.count++
					if local.count <= limit {
						local.matches = append(local.matches, match{
							NodeID:  nodeID,
							Line:    displayLine,
							Content: body,
						})
					}
				}
				local.truncated = errors.Is(sc.Err(), bufio.ErrTooLong)
				results[i] = local
			}(ctx, i, n.NodeID)
		}
		wg.Wait()
		matches := make([]match, 0, 64)
		total := 0
		truncated := false
		for _, res := range results {
			total += res.count
			truncated = truncated || res.truncated
			for _, m := range res.matches {
				if len(matches) >= limit {
					break
				}
				matches = append(matches, m)
			}
		}
		reply := map[string]any{
			"query":     q,
			"results":   matches,
			"total":     total,
			"truncated": truncated,
		}
		if stopped := budget.reason(ctx, bounds.Timeout); stopped != "" {
			reply["truncated"], reply["stopped"] = true, stopped
		}
		writeJSON(w, http.StatusOK, reply)
	}
}

// RunsGrepHandler searches the logs of the runs b lists for the q query
// value, within bounds.
func RunsGrepHandler(b backend.Backend, bounds SearchBounds) http.HandlerFunc {
	type match struct {
		RunID    string `json:"run_id"`
		Pipeline string `json:"pipeline"`
		NodeID   string `json:"node_id"`
		StepID   string `json:"step_id,omitempty"`
		Line     int    `json:"line"`
		Content  string `json:"content"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			writeErr(w, http.StatusBadRequest, errors.New("q is required"))
			return
		}
		needle := strings.ToLower(q)
		runLimit := 50
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				runLimit = n
			}
		}
		if runLimit > 1000 {
			runLimit = 1000
		}
		maxMatches := 5
		if v := r.URL.Query().Get("max_matches"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				maxMatches = n
			}
		}
		shaPrefixes := r.URL.Query()["sha"]
		for _, prefix := range append(slices.Clone(shaPrefixes), r.URL.Query()["nsha"]...) {
			prefix = strings.TrimSpace(prefix)
			if prefix == "" || strings.IndexFunc(prefix, func(ch rune) bool {
				return !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F'))
			}) >= 0 {
				writeErr(w, http.StatusBadRequest, errors.New("sha must be a hexadecimal prefix"))
				return
			}
		}
		filter := store.RunFilter{
			Pipelines:             r.URL.Query()["pipeline"],
			Statuses:              r.URL.Query()["status"],
			GitBranches:           r.URL.Query()["branch"],
			GitSHAPrefixes:        shaPrefixes,
			ExcludePipelines:      r.URL.Query()["npipeline"],
			ExcludeStatuses:       r.URL.Query()["nstatus"],
			ExcludeGitBranches:    r.URL.Query()["nbranch"],
			ExcludeGitSHAPrefixes: r.URL.Query()["nsha"],
			// perf: one row past the page tells a last page from a full one without a count.
			Limit: runLimit + 1,
		}
		if sinceStr := r.URL.Query().Get("since"); sinceStr != "" {
			if d, err := time.ParseDuration(sinceStr); err == nil && d > 0 {
				filter.Since = time.Now().Add(-d)
			}
		}
		if id := r.URL.Query().Get("after_id"); id != "" {
			at, err := strconv.ParseInt(r.URL.Query().Get("after_started_at"), 10, 64)
			if err != nil {
				writeErr(w, http.StatusBadRequest, errors.New("after_id needs a numeric after_started_at"))
				return
			}
			filter.AfterID, filter.AfterStartedAt = id, at
		}
		runs, err := b.ListRuns(r.Context(), filter)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		more := len(runs) > runLimit
		runs = runs[:min(len(runs), runLimit)]
		if ids, specified := r.URL.Query()["run_id"]; specified {
			allowed := make(map[string]bool, len(ids))
			for _, id := range ids {
				allowed[id] = true
			}
			kept := runs[:0]
			for _, run := range runs {
				if allowed[run.ID] {
					kept = append(kept, run)
				}
			}
			runs = kept
		}
		var matches []match
		total := 0
		truncated := false
		searched := 0
		runsMeta := make(map[string]*store.Run)
		ctx := r.Context()
		if bounds.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, bounds.Timeout)
			defer cancel()
		}
		budget := &searchBudget{maxBytes: bounds.MaxBytes}
		var last *store.Run
		for _, run := range runs {
			if ctx.Err() != nil || budget.stopped.Load() != nil || (maxMatches > 0 && len(matches) >= maxMatches) {
				truncated = true
				more = true
				break
			}
			last = run
			nodes, err := b.ListNodes(ctx, run.ID)
			if err != nil {
				truncated = true
				continue
			}
			searched++
			for _, node := range nodes {
				if maxMatches > 0 && len(matches) >= maxMatches {
					truncated = true
					break
				}
				content, err := b.ReadNodeLog(ctx, run.ID, node.NodeID, backend.ReadOpts{})
				if err != nil {
					truncated = true
					continue
				}
				if !budget.spend(len(content)) {
					truncated = true
					break
				}
				if len(content) == 0 {
					continue
				}
				sc := bufio.NewScanner(bytes.NewReader(content))
				sc.Buffer(make([]byte, 1<<16), 1<<20)
				displayLine := 0
				for sc.Scan() {
					d := parseDisplayLine(sc.Text())
					if !d.show {
						continue
					}
					displayLine++
					if !strings.Contains(strings.ToLower(d.body), needle) {
						continue
					}
					total++
					matches = append(matches, match{RunID: run.ID, Pipeline: run.Pipeline, NodeID: node.NodeID, StepID: d.step, Line: displayLine, Content: d.body})
					runsMeta[run.ID] = run
					if maxMatches > 0 && len(matches) >= maxMatches {
						truncated = true
						break
					}
				}
				truncated = truncated || errors.Is(sc.Err(), bufio.ErrTooLong)
			}
		}
		body := map[string]any{
			"query":         q,
			"matches":       matches,
			"runs":          runsMeta,
			"total":         total,
			"runs_scanned":  searched,
			"runs_matching": len(runs),
			"truncated":     truncated,
		}
		if stopped := budget.reason(ctx, bounds.Timeout); stopped != "" {
			body["truncated"], body["stopped"] = true, stopped
		}
		// safety: the instant travels as a string, because a browser reads a JSON number
		// past 2^53 nanoseconds as a different instant and the next page would skip runs.
		if more && last != nil {
			body["next_cursor"] = map[string]string{
				"after_id":         last.ID,
				"after_started_at": strconv.FormatInt(store.RunCursorKey(last.StartedAt), 10),
			}
		}
		writeJSON(w, http.StatusOK, body)
	}
}

// NodeLogsHandler serves the log of the {node} of run {id}.
func NodeLogsHandler(b backend.Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveLogs(b, w, r, r.PathValue("id"), r.PathValue("node"))
	}
}

// NodeLogCompletenessHandler reports whether the log of {node} in run {id} is whole.
func NodeLogCompletenessHandler(b backend.Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		runID, nodeID := r.PathValue("id"), r.PathValue("node")
		nodes, err := b.ListNodes(r.Context(), runID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		i := slices.IndexFunc(nodes, func(n *store.Node) bool { return n.NodeID == nodeID })
		if i < 0 {
			writeErr(w, http.StatusNotFound, fmt.Errorf("node %s not found in run %s", nodeID, runID))
			return
		}
		c, err := backend.NodeLogCompleteness(r.Context(), b, runID, nodes[i].NodeID)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, http.StatusOK, c)
	}
}

// NodeLogStreamHandler streams the log of {node} in run {id} as server-sent events.
func NodeLogStreamHandler(b backend.Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveLogStream(b, w, r, r.PathValue("id"), r.PathValue("node"))
	}
}

// EventsStreamHandler streams the events of run {id} as server-sent events.
func EventsStreamHandler(b backend.Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveEventsStream(b, w, r, r.PathValue("id"))
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// safety: the status is already sent, so a client that went away mid-body is the only failure left to see.
	if err := json.NewEncoder(w).Encode(body); err != nil {
		return
	}
}

func writeErr(w http.ResponseWriter, status int, err error) {
	message := err.Error()
	if status >= http.StatusInternalServerError {
		apierrhttp.NoteResponseError(w, err)
		message = "internal server error"
	}
	writeJSON(w, status, map[string]string{"error": message})
}
