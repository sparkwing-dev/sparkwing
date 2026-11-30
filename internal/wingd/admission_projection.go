package wingd

import (
	"context"
	"maps"
	"time"
)

type admissionEventObserver interface {
	RecordAdmissionEvent(context.Context, string, string, map[string]any) error
}

type admissionRunEvent struct {
	holder string
	kind   string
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
	d.admissionProjection = events
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range events {
			if ctx.Err() != nil {
				d.cfg.logf("run admission events: shutdown deadline dropped %d records", 1+len(events))
				return
			}
			if err := observer.RecordAdmissionEvent(ctx, event.holder, event.kind, event.data); err != nil {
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
		d.admissionRunEvents = append(d.admissionRunEvents, admissionRunEvent{holder, kind, maps.Clone(data)})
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
		d.cfg.logf("run admission events: buffer full, dropped %d records", dropped)
	}
}
