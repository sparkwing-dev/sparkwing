package nodehost

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

const planningLogBufferBytes = 8 << 20

type planningOutput struct {
	frame       *nodewire.FrameLog
	level, text string
	timestamp   string
	eof         bool
	// perf: a host-read byte stream skips the base64 round trip SDK frames take.
	key  string
	base nodewire.FrameLog
}

type planningLogs struct {
	mu             sync.Mutex
	masker         *secrets.Masker
	sink           func(context.Context, nodewire.FrameLog) error
	fail           func(error)
	known, debug   bool
	show           bool
	buffer         []planningOutput
	presenter      *secrets.LogStreams
	bytes, dropped int
	err            error
	timer          *time.Timer
	revision       uint64
	closed         bool
	withheld       string
}

func (l *planningLogs) write(ctx context.Context, record nodewire.FrameLog) error {
	if record.Level == "debug" && !l.debug {
		return nil
	}
	record.Attrs = append(json.RawMessage(nil), record.Attrs...)
	return l.output(ctx, planningOutput{frame: &record}, len(record.TS)+len(record.Level)+len(record.Step)+len(record.Event)+len(record.Message)+len(record.Attrs)+len(record.Stream)+len(record.StreamData)+64)
}

func (l *planningLogs) text(ctx context.Context, level, text string, eof bool) error {
	return l.output(ctx, planningOutput{level: level, text: text, timestamp: time.Now().UTC().Format(time.RFC3339Nano), eof: eof}, len(text)+64)
}

func (l *planningLogs) stream(ctx context.Context, key string, base nodewire.FrameLog, chunk []byte, eof bool) error {
	return l.output(ctx, planningOutput{key: key, base: base, text: string(chunk), eof: eof}, len(chunk)+len(base.Step)+128)
}

func (l *planningLogs) output(ctx context.Context, output planningOutput, size int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	if l.known {
		return l.emit(ctx, output)
	}
	if size > planningLogBufferBytes-l.bytes {
		l.dropped++
		return nil
	}
	l.buffer = append(l.buffer, output)
	l.bytes += size
	return nil
}

func (l *planningLogs) gate() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.known = false
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
}

func (l *planningLogs) explain(reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.withheld = reason
}

func (l *planningLogs) omitRemedy() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.withheld, _, _ = strings.Cut(l.withheld, "; to see ")
}

func (l *planningLogs) release(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.releaseLocked(ctx)
}

func (l *planningLogs) releaseLocked(ctx context.Context) error {
	l.known = true
	for _, output := range l.buffer {
		if err := l.emit(ctx, output); err != nil {
			break
		}
	}
	l.buffer, l.bytes = nil, 0
	if l.err == nil && l.dropped > 0 {
		l.err = l.sink(ctx, l.masker.Log(nodewire.FrameLog{Level: "warn", Message: fmt.Sprintf("sparkwing: %d log records dropped before secret declarations were known", l.dropped)}))
	}
	l.dropped = 0
	// safety: gate stopped the timer of any partial line written before it.
	l.flushWhenIdle(ctx)
	return l.err
}

func (l *planningLogs) finish(ctx context.Context) error {
	done := make(chan error, 1)
	// safety: an unresponsive sink must not extend the owner's shutdown budget.
	go func() { done <- l.finishOutput(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (l *planningLogs) finishOutput(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	if l.err == nil {
		l.err = context.Cause(ctx)
	}
	if l.err == nil && !l.known && l.show {
		l.err = l.releaseLocked(ctx)
	}
	if l.err == nil && !l.known && len(l.buffer)+l.dropped > 0 {
		message := fmt.Sprintf("sparkwing: output withheld because secret declarations were unavailable (%d records)", len(l.buffer)+l.dropped)
		if l.withheld != "" {
			message += ": " + l.withheld
		}
		l.err = l.sink(ctx, l.masker.Log(nodewire.FrameLog{Level: "warn", Message: message}))
	}
	// safety: while the gate is closed the presenter holds only text that arrived before it closed.
	if l.err == nil && l.presenter != nil {
		for _, frame := range l.presenter.Flush() {
			if l.err = l.sink(ctx, frame); l.err != nil {
				break
			}
		}
	}
	l.buffer, l.bytes, l.dropped = nil, 0, 0
	return l.err
}

func (l *planningLogs) emit(ctx context.Context, output planningOutput) error {
	l.revision++
	if l.presenter == nil {
		l.presenter = secrets.NewLogStreams(l.masker)
	}
	var frames []nodewire.FrameLog
	if output.frame != nil {
		var err error
		frames, err = l.presenter.Push(*output.frame)
		if err != nil {
			l.err = err
			return err
		}
	} else if output.key != "" {
		frames = l.presenter.Text(output.key, output.base, output.text, output.eof)
	} else {
		frames = l.presenter.Text("raw:"+output.level, nodewire.FrameLog{Level: output.level, TS: output.timestamp}, output.text, output.eof)
	}
	for _, frame := range frames {
		if l.err = l.sink(ctx, frame); l.err != nil {
			break
		}
	}
	l.flushWhenIdle(ctx)
	return l.err
}

func (l *planningLogs) flushWhenIdle(ctx context.Context) {
	if l.err != nil || l.closed || l.presenter == nil || !l.presenter.Buffered() {
		return
	}
	if l.timer != nil {
		l.timer.Stop()
	}
	current := l.revision
	l.timer = time.AfterFunc(25*time.Millisecond, func() { l.idle(ctx, current) })
}

func (l *planningLogs) idle(ctx context.Context, current uint64) {
	l.mu.Lock()
	defer func() {
		err, fail := l.err, l.fail
		l.mu.Unlock()
		if err != nil && fail != nil {
			fail(err)
		}
	}()
	// safety: Stop cannot recall a timer that fired while a slow emit held mu; flushing then splits a line still arriving.
	if current != l.revision {
		return
	}
	l.timer = nil
	if !l.known || l.closed || l.err != nil || l.presenter == nil {
		return
	}
	for _, frame := range l.presenter.Idle() {
		if l.err = l.sink(ctx, frame); l.err != nil {
			break
		}
	}
}

func (l *planningLogs) writer(ctx context.Context, level string) *planningLogWriter {
	return &planningLogWriter{logs: l, ctx: ctx, level: level}
}

type planningLogWriter struct {
	logs  *planningLogs
	ctx   context.Context
	level string
}

func (w *planningLogWriter) Write(p []byte) (int, error) {
	if err := w.logs.text(w.ctx, w.level, string(p), false); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *planningLogWriter) close() error { return w.logs.text(w.ctx, w.level, "", true) }
