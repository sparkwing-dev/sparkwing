//go:build !windows

package wingd

import (
	"os"
	"os/signal"
	"syscall"
)

func (d *Daemon) startDiagnostics(ctxDone <-chan struct{}) <-chan struct{} {
	return watchDiagnosticSignal(ctxDone, d.quit, d.writeDiagnosticDump)
}

func watchDiagnosticSignal(ctxDone, quit <-chan struct{}, dump func()) <-chan struct{} {
	ch := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(ch, syscall.SIGUSR1)
	go func() {
		defer close(done)
		defer signal.Stop(ch)
		for {
			select {
			case <-ctxDone:
				return
			case <-quit:
				return
			case <-ch:
				dump()
			}
		}
	}()
	return done
}
