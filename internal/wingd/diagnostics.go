package wingd

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"time"
)

const diagnosticsStackBytes = 2 << 20

func (d *Daemon) diagnosticSummary() string {
	if !d.mu.TryLock() {
		return fmt.Sprintf("goroutines=%d counts=unavailable (daemon mutex held) version=%s",
			runtime.NumGoroutine(), d.cfg.Version)
	}
	conns := len(d.conns)
	leases := len(d.leaseRun)
	holders, waiters := 0, 0
	for c := range d.conns {
		switch c.role {
		case roleHolder:
			holders++
		case roleWaiter:
			waiters++
		}
	}
	d.mu.Unlock()
	return fmt.Sprintf("goroutines=%d conns=%d holders=%d waiters=%d leases=%d version=%s",
		runtime.NumGoroutine(), conns, holders, waiters, leases, d.cfg.Version)
}

func (d *Daemon) writeDiagnosticDump() {
	if _, err := RotateLogOverCap(d.cfg.Home); err != nil {
		d.cfg.logf("diagnostics: could not rotate the daemon log: %v", err)
	}
	summary, stacks := d.diagnosticSummary(), dumpGoroutineStacks(diagnosticsStackBytes)
	path, err := LogPath(d.cfg.Home)
	if err == nil {
		dump := fmt.Sprintf("%s %s\n%s", d.now().UTC().Format(time.RFC3339Nano), summary, stacks)
		err = writeAtomicFile(path+".stacks", []byte(dump))
	}
	if err != nil {
		d.cfg.logf("diagnostics: could not save the goroutine dump: %v", err)
	}
	d.cfg.logf("diagnostics: %s", summary)
	d.cfg.logf("diagnostics: goroutine dump\n%s", stacks)
}

func dumpGoroutineStacks(maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = diagnosticsStackBytes
	}
	buf := make([]byte, maxBytes)
	n := runtime.Stack(buf, true)
	return string(buf[:n])
}

// StartLocalRunnerDiagnostics listens for stack dump requests until done closes.
func StartLocalRunnerDiagnostics(done <-chan struct{}, home, id string) <-chan struct{} {
	return startLocalRunnerDiagnostics(done, home, id, func(err error) {
		if err != nil {
			slog.Warn("could not save runner goroutine dump", "err", err)
		}
	})
}

func startLocalRunnerDiagnostics(done <-chan struct{}, home, id string, report func(error)) <-chan struct{} {
	path := filepath.Join(home, "runners", LocalRunnerServiceName(home, id), "runner.log.stacks")
	return watchDiagnosticSignal(done, nil, func() { report(writeRunnerDiagnosticDump(path)) })
}

func writeRunnerDiagnosticDump(path string) error {
	return writeAtomicFile(path, []byte(fmt.Sprintf("%s goroutines=%d\n%s",
		time.Now().UTC().Format(time.RFC3339Nano), runtime.NumGoroutine(), dumpGoroutineStacks(diagnosticsStackBytes))))
}
