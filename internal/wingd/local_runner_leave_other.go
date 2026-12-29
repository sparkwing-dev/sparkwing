//go:build !darwin

package wingd

// LocalRunnerOwnedByLaunchd is false because launchd runs only on macOS.
func LocalRunnerOwnedByLaunchd(string, string) bool { return false }

// LeaveLaunchd has nothing to remove outside macOS.
func LeaveLaunchd(string, string) error { return nil }
