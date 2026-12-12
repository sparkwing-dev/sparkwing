//go:build windows

package wingd

func (d *Daemon) startDiagnostics(done <-chan struct{}) <-chan struct{} {
	return watchDiagnosticSignal(done, d.quit, d.writeDiagnosticDump)
}

func watchDiagnosticSignal(<-chan struct{}, <-chan struct{}, func()) <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}
