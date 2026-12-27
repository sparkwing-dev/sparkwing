package wingd

import (
	"context"
	"maps"
	"time"
)

type admissionEventObserver interface {
	RecordAdmissionEvent(ctx context.Context, holder, kind string, at time.Time, data map[string]any) error
}

type admissionRunEvent struct {
	holder string
	kind   string
	at     time.Time
	data   map[string]any
}

const admissionProjectionCapacity = 1024

func (d *Daemon) startAdmissionProjection(ctx context.Context) func() {
	observer, ok := d.cfg.Runs.(admissionEventObserver)
	if !ok {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	events := make(chan admissionRunEvent, admissionProjectionCapacity)
	// safety: startup installs the channel before the daemon starts any admission workers.
	d.admissionProjection = events
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range events {
			if ctx.Err() != nil {
				d.cfg.logf("run admission events: shutdown deadline dropped %d records", 1+len(events))
				return
			}
			if err := observer.RecordAdmissionEvent(ctx, event.holder, event.kind, event.at, event.data); err != nil {
				d.cfg.logf("run admission event: %v", err)
			}
		}
	}()
	return func() {
		d.mu.Lock()
		d.admissionProjection = nil
		close(events)
		d.mu.Unlock()
		timer := time.AfterFunc(apiDrainWindow, cancel)
		defer timer.Stop()
		defer cancel()
		<-done
	}
}

func (d *Daemon) stageAdmissionRunEvent(holder, kind string, data map[string]any) {
	if d.admissionProjection != nil {
		d.admissionRunEvents = append(d.admissionRunEvents, admissionRunEvent{holder, kind, d.now(), maps.Clone(data)})
	}
}

func (d *Daemon) publishAdmissionRunEvents() {
	dropped := 0
	for _, event := range d.admissionRunEvents {
		select {
		case d.admissionProjection <- event:
		default:
			dropped++
		}
	}
	clear(d.admissionRunEvents)
	d.admissionRunEvents = d.admissionRunEvents[:0]
	if dropped > 0 {
		reason := "buffer full"
		if d.admissionProjection == nil {
			reason = "projection stopped"
		}
		d.cfg.logf("run admission events: %s, dropped %d records", reason, dropped)
	}
}
