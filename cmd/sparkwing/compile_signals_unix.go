//go:build !windows

package main

import (
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func terminationSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
}

func reraise(sig os.Signal) {
	unix, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	signal.Reset(unix)
	if err := syscall.Kill(os.Getpid(), unix); err != nil {
		slog.Default().Debug("re-raise termination signal", "signal", unix, "err", err)
		return
	}
	// safety: another thread may take the signal, so kill can return first and the caller would exit 1 instead.
	// The wait is bounded because a signal this process was started to ignore never ends it.
	time.Sleep(time.Second)
}
