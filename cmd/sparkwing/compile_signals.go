package main

import (
	"context"
	"os"
	"os/signal"
	"sync/atomic"
)

// interruptContext arms the termination signals for a stretch of the CLI's own
// work. The returned context is cancelled by the first one; stop unregisters
// the handler. On Unix, a signal ignored when the process started is not armed,
// and once a signal was caught, raise does not return: the process ends by that
// signal. A second signal takes its default action, because the handler is
// unregistered as soon as the first arrives.
func interruptContext() (ctx context.Context, stop, raise func()) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, terminationSignals()...)
	var caught atomic.Pointer[os.Signal]
	go func() {
		select {
		case sig := <-ch:
			signal.Stop(ch)
			caught.Store(&sig)
			cancel()
		case <-ctx.Done():
		}
	}()
	stop = func() {
		signal.Stop(ch)
		cancel()
	}
	raise = func() {
		if sig := caught.Load(); sig != nil {
			reraise(*sig)
		}
	}
	return ctx, stop, raise
}
