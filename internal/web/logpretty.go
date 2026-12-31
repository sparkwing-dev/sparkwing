package web

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/logpretty"
)

const (
	mediaTypeNDJSON = "application/x-ndjson"
	mediaTypeANSI   = "text/x-ansi"
	mediaTypePlain  = "text/plain"
)

// safety: bufio.Scanner abandons the whole remaining input past its buffer,
// not just the line that overran it, so silence would read as end of log.
const logTruncationNotice = "sparkwing: a log line over 1 MiB stopped this log here; request format=raw for the complete log"

type logFormat int

const (
	formatPlain logFormat = iota
	formatANSI
	formatRaw
)

func negotiateLogFormat(r *http.Request) logFormat {
	if q := r.URL.Query().Get("format"); q != "" {
		switch q {
		case "raw", "ndjson":
			return formatRaw
		case "ansi", "color":
			return formatANSI
		default:
			return formatPlain
		}
	}
	accept := r.Header.Get("Accept")
	switch {
	case strings.Contains(accept, mediaTypeNDJSON):
		return formatRaw
	case strings.Contains(accept, mediaTypeANSI):
		return formatANSI
	default:
		return formatPlain
	}
}

func contentTypeFor(f logFormat) string {
	switch f {
	case formatRaw:
		return mediaTypeNDJSON + "; charset=utf-8"
	case formatANSI:
		return mediaTypeANSI + "; charset=utf-8"
	default:
		return mediaTypePlain + "; charset=utf-8"
	}
}

func renderJSONL(src []byte, w io.Writer, f logFormat) {
	useColor := f == formatANSI
	pr := logpretty.NewPrettyRendererTo(w, useColor)
	scanner := bufio.NewScanner(bytes.NewReader(src))
	// perf: 1 MiB cap matches the largest single-line payload seen in CI; default 64 KiB drops lines silently.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			fmt.Fprintln(w)
			continue
		}
		var rec logpretty.Record
		if err := json.Unmarshal(line, &rec); err != nil {
			if f == formatPlain {
				_, _ = w.Write([]byte(logpretty.StripANSI(string(line))))
			} else {
				_, _ = w.Write(line)
			}
			fmt.Fprintln(w)
			continue
		}
		if f == formatPlain {
			rec.Msg = logpretty.StripANSI(rec.Msg)
		}
		pr.Emit(rec)
	}
	pr.Flush()
	if errors.Is(scanner.Err(), bufio.ErrTooLong) {
		fmt.Fprintln(w, logTruncationNotice)
	}
}

func streamPrettySSE(body io.Reader, w io.Writer, flush func() error, f logFormat) error {
	gone := false
	write := func(format string, a ...any) {
		if _, err := fmt.Fprintf(w, format, a...); err != nil {
			gone = true
		}
	}
	send := func() {
		if err := flush(); err != nil {
			gone = true
		}
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for !gone && scanner.Scan() {
		raw := scanner.Bytes()
		switch {
		case len(raw) == 0:
			write("\n")
			send()
		case raw[0] == ':':
			write("%s\n", raw)
			send()
		case bytes.HasPrefix(raw, []byte("data: ")):
			for _, line := range renderSSELogLine(raw[len("data: "):], f) {
				write("data: %s\n", line)
			}
		default:
			write("%s\n", raw)
		}
	}
	if gone || !errors.Is(scanner.Err(), bufio.ErrTooLong) {
		return scanner.Err()
	}
	write("data: %s\n\n", logTruncationNotice)
	send()
	return nil
}

func renderSSELogLine(payload []byte, f logFormat) []string {
	var rec logpretty.Record
	if err := json.Unmarshal(payload, &rec); err != nil {
		if f == formatPlain {
			return []string{logpretty.StripANSI(string(payload))}
		}
		return []string{string(payload)}
	}
	if f == formatPlain {
		rec.Msg = logpretty.StripANSI(rec.Msg)
	}
	var buf bytes.Buffer
	pr := logpretty.NewPrettyRendererTo(&buf, f == formatANSI)
	pr.Emit(rec)
	pr.Flush()
	return strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
}
