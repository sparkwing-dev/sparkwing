package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/pkg/color"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func runRunsLogs(ctx context.Context, inv clisurface.Invocation) error {
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, runLogOutput(inv))
	}
	if _, err := parseRunLogs(inv); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	options, closeTransport, err := connectorFor(inv.Command.Path)(ctx, inv.Value("profile"))
	if err != nil {
		return observationError(err)
	}
	defer closeTransport()
	reader, err := client.NewLogReader(options)
	if err != nil {
		return observationError(err)
	}
	runs, err := client.NewRunReader(options)
	if err != nil {
		return observationError(err)
	}
	return observeRunLogs(ctx, inv, reader, runs, os.Stdout, os.Stderr, waitStatusPoll)
}

func followControllerRunLogs(ctx context.Context, options client.EngineOptions, run, format string, out, diagnostics io.Writer, wait func(context.Context, time.Duration) error, verbose, local bool) error {
	inv := clisurface.Invocation{Command: clisurface.Command{Path: "sparkwing runs logs"}, Flags: map[string][]string{"run": {run}, "follow": {"true"}, "output": {format}, "verbose": {strconv.FormatBool(verbose)}}}
	newReader := client.NewLogReader
	if local {
		newReader = client.NewLocalLogFollower
	}
	reader, err := newReader(options)
	if err != nil {
		return err
	}
	return observeRunLogs(ctx, inv, reader, nil, out, diagnostics, wait)
}

func retryableRunRead(err error) bool {
	var failure *apierr.Error
	if errors.As(err, &failure) {
		return failure.Code == hosterr.Unavailable
	}
	return client.RetryableTransportError(err)
}

// perf: a foreground local run reads its own machine's controller, so a short poll shows step output and
// the run's end promptly; remote followers keep the one-second poll.
const localFollowPoll = 200 * time.Millisecond

// perf: the first wait after hosting returns ends at once, so the final logs are read without a poll's delay.
func localFollowWait(hosted <-chan struct{}) func(context.Context, time.Duration) error {
	return func(ctx context.Context, _ time.Duration) error {
		timer := time.NewTimer(localFollowPoll)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		case <-hosted:
			hosted = nil
		}
		return nil
	}
}

func parseRunLogs(inv clisurface.Invocation) (controllerwire.LogQuery, error) {
	q := controllerwire.LogQuery{Job: inv.Value("job"), Lines: inv.Value("lines"), Grep: inv.Value("grep"), Cursor: inv.Value("cursor"), Tree: inv.Bool("tree"), EventsOnly: inv.Bool("events-only"), NoEvents: inv.Bool("no-events")}
	if inv.Has("tail") {
		v := logFlagInt(inv, "tail")
		q.Tail = &v
	}
	if inv.Has("head") {
		v := logFlagInt(inv, "head")
		q.Head = &v
	}
	if inv.Has("since") {
		q.Since, _ = clisurface.ParseLookback(inv.Value("since"))
	}
	if err := q.Validate(); err != nil {
		return q, logUsage(inv, err.Error())
	}
	searching := inv.Command.Path == "sparkwing runs grep"
	switch {
	case inv.Value("run") == "" && !searching:
		return q, logUsage(inv, "pass --run <id> to read a run's logs, or search across runs with "+followUpCommand("runs grep --grep <pattern>")+"; "+followUpCommand("runs list")+" shows run IDs")
	case inv.Value("run") == "":
		if _, err := parseLogSearch(inv, time.Now()); err != nil {
			return q, err
		}
	case searching:
		if q.Grep == "" {
			return q, logUsage(inv, "--grep requires a pattern")
		}
		for _, name := range []string{"pipeline", "status", "branch", "sha", "started-after", "started-before", "limit", "max-matches", "quiet", "cursor"} {
			if inv.Has(name) {
				return q, logUsage(inv, "--"+name+" searches across runs; drop --run to use it")
			}
		}
	}
	return q, nil
}

func observeRunLogs(ctx context.Context, inv clisurface.Invocation, reader controllerwire.LogReader, runs controllerwire.RunReader, out, diagnostics io.Writer, wait func(context.Context, time.Duration) error) (err error) {
	defer func() { err = observationError(err) }()
	query, err := parseRunLogs(inv)
	if err != nil {
		return err
	}
	if inv.Value("run") == "" {
		return searchRunLogs(ctx, inv, reader, out, diagnostics)
	}
	if wait == nil {
		wait = waitStatusPoll
	}
	seen := map[string]bool{query.Cursor: true}
	progress := admissionProgressFor(inv, reader, query)
	stream := &logStream{ctx: ctx, run: inv.Value("run"), historical: !inv.Bool("follow")}
	if runs != nil {
		stream.runs = runs
	} else {
		stream.runs, _ = reader.(runDetailReader)
	}
	readHeld := reader.ReadLogs
	if follower, ok := reader.(interface {
		ReadHeldLogs(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error)
	}); ok {
		readHeld = follower.ReadHeldLogs
	}
	idlePages := 0
	for {
		read := reader.ReadLogs
		if idlePages == 2 {
			read = readHeld
		}
		page, err := read(ctx, inv.Value("run"), query)
		if err != nil {
			if inv.Bool("follow") && retryableRunRead(err) {
				if err := wait(ctx, time.Second); err != nil {
					return fmt.Errorf("log observation incomplete: %w", err)
				}
				continue
			}
			return err
		}
		if err := page.Validate(query.Cursor); err != nil {
			return invalidObservation(err.Error())
		}
		if page.NextCursor != "" && page.NextCursor != query.Cursor && seen[page.NextCursor] {
			return invalidObservation("controller repeated an earlier log cursor")
		}
		liveProgress := !page.Complete || progress != nil && len(progress.waits) > 0
		for _, record := range page.Records {
			if progress.announced(record) {
				stream.admitted = append(stream.admitted, record.JobID)
			}
			if liveProgress && progress.observe(record) {
				continue
			}
			if runLogOutput(inv) == "json" && inv.Bool("verbose") {
				err = json.NewEncoder(out).Encode(record)
			} else if runLogOutput(inv) == "pretty" {
				err = stream.write(out, record)
			} else {
				err = writeLogRecord(out, record, runLogOutput(inv), inv.Command.Path == "sparkwing runs grep" && runLogOutput(inv) == "json")
			}
			if err != nil {
				return err
			}
		}
		if !page.Truncated && !page.Complete {
			if err := progress.write(ctx, out, diagnostics, runLogOutput(inv), time.Now()); err != nil {
				return err
			}
		}
		if !page.Truncated && (!inv.Bool("follow") || page.Complete) {
			if inv.Command.Path != "sparkwing runs grep" {
				if err := writeUnloggedFailures(ctx, inv, runs, query.Job, out, diagnostics); err != nil {
					return err
				}
			}
			if len(page.Incomplete) > 0 {
				return fmt.Errorf("logs incomplete: %s", page.Incomplete[0].Reason)
			}
			if !page.Complete && inv.Command.Path == "sparkwing runs grep" {
				return fmt.Errorf("logs incomplete: final log segments are still pending; search again after the run finishes")
			}
			if !page.Complete {
				return fmt.Errorf("logs incomplete: final log segments are still pending; use --follow to wait for the remaining output")
			}
			return nil
		}
		// perf: frequent commits already reach the next poll. Hold once consecutive polls find no progress.
		idle := !page.Truncated && len(page.Records) == 0 && len(page.Incomplete) == 0 && page.NextCursor == query.Cursor
		if idle {
			idlePages = min(2, idlePages+1)
		} else {
			idlePages = 0
		}
		query.Cursor = page.NextCursor
		seen[query.Cursor] = true
		if !page.Truncated && (!page.Held || !idle) {
			if err := wait(ctx, time.Second); err != nil {
				return fmt.Errorf("log observation incomplete: %w", err)
			}
		}
	}
}

func writeUnloggedFailures(ctx context.Context, inv clisurface.Invocation, runs controllerwire.RunReader, job string, out, diagnostics io.Writer) error {
	if runs == nil {
		return nil
	}
	detail, err := runs.ReadRun(ctx, inv.Value("run"))
	if err != nil {
		return err
	}
	if runLogOutput(inv) == "pretty" {
		detail, err := withSteps(ctx, runs, detail, diagnostics)
		if err != nil {
			return err
		}
		return writeFailureBlock(out, detail, job, inv.Value("profile"))
	}
	if detail.Failure != "" && job == "" {
		if runLogOutput(inv) == "json" {
			err = json.NewEncoder(out).Encode(struct {
				controllerwire.LogRecord
				Hint string `json:"hint,omitempty"`
			}{controllerwire.LogRecord{RunID: detail.ID, Event: "run_error", Line: detail.Failure}, planFailureHint(detail)})
		} else {
			var text strings.Builder
			writeRunError(&text, detail)
			_, err = io.WriteString(out, text.String())
		}
		if err != nil {
			return err
		}
	}
	started := map[string]bool{}
	for _, attempt := range detail.Attempts {
		started[attempt.JobID] = true
	}
	for _, failed := range detail.Jobs {
		if failed.Error == "" || started[failed.ID] || job != "" && failed.ID != job {
			continue
		}
		if runLogOutput(inv) == "json" {
			err = json.NewEncoder(out).Encode(controllerwire.LogRecord{RunID: detail.ID, Event: "job_failed_before_start", JobID: failed.ID, Line: failed.Error})
		} else {
			_, err = fmt.Fprintf(out, "%s failed before it started, so it has no logs; its error:\n  %s\n", opsview.DisplayText(failed.ID), opsview.DisplayBlock(failed.Error, "  "))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func writeLogRecord(out io.Writer, record controllerwire.LogRecord, format string, search bool) error {
	var diagnostic struct {
		LeaseKeeper   bool `json:"host_lease_keeper"`
		RequestTiming bool `json:"host_request_timing"`
	}
	if json.Unmarshal([]byte(record.Line), &diagnostic) == nil && (diagnostic.LeaseKeeper || diagnostic.RequestTiming) && !(format == "json" && search) {
		return nil
	}
	if format == "json" {
		return json.NewEncoder(out).Encode(record)
	}
	if format == "pretty" && !search {
		return (&logStream{}).write(out, record)
	}
	line := record.Line
	if record.Event != "" {
		line = eventDetail(record.Line)
	} else if frame, ok := decodeFrame(line); ok {
		line = frameLine(frame)
	}
	if format == "plain" && !search {
		if record.Event != "" {
			line = eventText(record, line)
		}
		_, err := fmt.Fprintln(out, line)
		return err
	}
	subject := record.Event
	if record.JobID != "" {
		subject = record.JobID
		if record.StepID != "" {
			subject += "/" + record.StepID
		}
		subject += " " + record.Event
	}
	if record.Subject != nil {
		if attempt := record.Subject.Attempt; attempt != nil {
			subject = attempt.NodeID + "#" + strconv.FormatInt(attempt.Attempt, 10)
		} else if unit := record.Subject.Unit; unit != nil {
			subject = string(unit.Kind)
		}
	}
	if format == "pretty" || search {
		line = opsview.DisplayText(line)
		subject = opsview.DisplayText(subject)
		record.RunID = opsview.DisplayText(record.RunID)
	}
	if record.Event != "" && line == "" {
		_, err := fmt.Fprintf(out, "%s/%s:%d\n", record.RunID, subject, record.LineNo)
		return err
	}
	_, err := fmt.Fprintf(out, "%s/%s:%d: %s\n", record.RunID, subject, record.LineNo, line)
	return err
}

func decodeFrame(line string) (nodewire.FrameLog, bool) {
	var frame nodewire.FrameLog
	if json.Unmarshal([]byte(line), &frame) != nil {
		return frame, false
	}
	_, timestampError := time.Parse(time.RFC3339Nano, frame.TS)
	return frame, timestampError == nil || (frame.Message != "" || frame.Event != "") && (frame.Level != "" || frame.Event != "" || frame.Step != "" || len(frame.Attrs) > 0)
}

func frameLine(frame nodewire.FrameLog) string {
	line := frame.Message
	// safety: a blank exec_line is a blank line of command output;
	// printing the event name there invented text the command never wrote.
	if line == "" && frame.Event != "exec_line" {
		line = frame.Event
	}
	if detail := eventValue(frame.Attrs); detail != "" {
		if line != "" {
			line += ": "
		}
		line += detail
	}
	return line
}

func eventText(record controllerwire.LogRecord, detail string) string {
	words := strings.ReplaceAll(record.Event, "_", " ")
	if rest, ok := strings.CutPrefix(words, "job "); ok && record.JobID != "" {
		words = "job " + record.JobID + " " + rest
	}
	if detail == "" {
		return words
	}
	return words + ": " + detail
}

// safety: event payloads are JSON objects shown as their values; a null or empty payload
// shows nothing, and any other non-object stays verbatim so no detail is lost.
func eventDetail(payload string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(payload), &fields) != nil || fields == nil {
		if payload == "null" {
			return ""
		}
		return payload
	}
	if reason, ok := fields["reason"]; ok && len(fields) == 1 {
		return eventValue(reason)
	}
	if _, result := fields["Outcome"]; result {
		var parts []string
		for _, field := range []struct{ key, label string }{{"attempt", "attempt"}, {"Reason", "reason"}, {"MaskedError", "error"}, {"ExitCode", "exit_code"}} {
			if value := fields[field.key]; len(value) != 0 && string(value) != "null" && string(value) != `""` {
				parts = append(parts, field.label+"="+eventValue(value))
			}
		}
		return strings.Join(parts, " ")
	}
	return attributeDetail(fields)
}

func attributeDetail(fields map[string]json.RawMessage) string {
	keys := slices.Sorted(maps.Keys(fields))
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+eventValue(fields[key]))
	}
	return strings.Join(parts, " ")
}

func eventValue(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil {
		return attributeDetail(fields)
	}
	var values []json.RawMessage
	if json.Unmarshal(raw, &values) == nil {
		parts := make([]string, 0, len(values))
		for _, value := range values {
			parts = append(parts, eventValue(value))
		}
		return strings.Join(parts, ",")
	}
	return string(raw)
}

func logFlagInt(inv clisurface.Invocation, name string) int {
	n, _ := strconv.Atoi(inv.Value(name))
	return n
}

func logUsage(inv clisurface.Invocation, message string) error {
	return &clisurface.UsageError{Path: inv.Command.Path, Message: message}
}

func runLogOutput(inv clisurface.Invocation) string {
	return inv.Output(color.IsInteractiveStdout())
}
