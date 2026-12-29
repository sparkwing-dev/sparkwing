//go:build !darwin

package wingd

// SetLocalRunnerOpenFiles keeps the inherited limit outside macOS.
func SetLocalRunnerOpenFiles() error { return nil }
