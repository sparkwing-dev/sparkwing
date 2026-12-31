//go:build !windows

package main

import (
	"os"
	"os/signal"
	"slices"
	"syscall"
)

// safety: Notify catches a signal the parent set to be ignored, and Go forgets that state after the first Notify.
var caughtSignals = slices.DeleteFunc([]os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}, signal.Ignored)

func terminationSignals() []os.Signal { return caughtSignals }

func reraise(sig os.Signal) {
	unix, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	signal.Reset(unix)
	if err := syscall.Kill(os.Getpid(), unix); err != nil {
		os.Exit(128 + int(unix))
	}
	// safety: another thread may take the signal, so kill can return before the process ends.
	select {}
}
