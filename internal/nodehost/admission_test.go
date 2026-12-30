package nodehost

import (
	"context"
	"sync"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type fakeDaemon struct {
	mu       sync.Mutex
	reqs     []wingwire.AdmissionRequest
	leases   map[string]*fakeLease
	live     int
	granted  int
	released int
	hostGate chan struct{}
	queued   chan string
	admitted chan wingwire.AdmissionRequest
}

func newFakeDaemon() *fakeDaemon {
	return &fakeDaemon{leases: map[string]*fakeLease{}, queued: make(chan string, 64)}
}

func (d *fakeDaemon) Acquire(ctx context.Context, req wingwire.AdmissionRequest, onQueued func(wingwire.Queued)) (Lease, error) {
	d.mu.Lock()
	d.reqs = append(d.reqs, req)
	d.mu.Unlock()
	if d.hostGate != nil {
		select {
		case <-d.hostGate:
		default:
			onQueued(wingwire.Queued{RunID: string(req.RunID), Position: 1})
			d.queued <- string(req.RunID)
			select {
			case <-d.hostGate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	l := &fakeLease{
		d: d, req: req, done: make(chan struct{}),
		cancel: make(chan wingwire.Cancel, 1), lose: make(chan error, 1), probes: make(chan string), acks: make(chan string, 1),
		watchDone: make(chan struct{}),
	}
	d.mu.Lock()
	d.leases[string(req.RunID)] = l
	d.live++
	d.granted++
	d.mu.Unlock()
	if d.admitted != nil {
		d.admitted <- req
	}
	return l, nil
}

func (d *fakeDaemon) counts() (live, granted, released int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.live, d.granted, d.released
}

func (d *fakeDaemon) requests() []wingwire.AdmissionRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]wingwire.AdmissionRequest(nil), d.reqs...)
}

type fakeLease struct {
	d         *fakeDaemon
	req       wingwire.AdmissionRequest
	once      sync.Once
	done      chan struct{}
	cancel    chan wingwire.Cancel
	lose      chan error
	probes    chan string
	acks      chan string
	watching  sync.WaitGroup
	watchDone chan struct{}
}

func (l *fakeLease) Token() string { return "lease-" + string(l.req.RunID) }

func (l *fakeLease) Release() error {
	l.once.Do(func() {
		d := l.d
		d.mu.Lock()
		d.live--
		d.released++
		d.mu.Unlock()
		close(l.done)
	})
	return nil
}

// hack: the fake answers liveness probes only while Watch runs, as the real
// client answers them only from its lease watcher.
func (l *fakeLease) Watch(onCancel func(wingwire.Cancel)) error {
	l.watching.Add(1)
	defer l.watching.Done()
	defer close(l.watchDone)
	for {
		select {
		case <-l.done:
			return nil
		case c := <-l.cancel:
			onCancel(c)
		case err := <-l.lose:
			return err
		case nonce := <-l.probes:
			l.acks <- nonce
		}
	}
}

func (d *fakeDaemon) only(t *testing.T) *fakeLease {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.leases) != 1 {
		t.Errorf("%d leases, want 1", len(d.leases))
		return nil
	}
	for _, l := range d.leases {
		return l
	}
	return nil
}
