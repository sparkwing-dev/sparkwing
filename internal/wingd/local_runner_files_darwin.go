package wingd

import (
	"fmt"
	"syscall"
)

const localRunnerOpenFiles = 4096

// SetLocalRunnerOpenFiles sets the open file limit that this runner's jobs inherit. launchd starts an
// installed controller with a limit of 256, which is too low for many builds.
func SetLocalRunnerOpenFiles() error {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return fmt.Errorf("read the open file limit: %w", err)
	}
	// safety: Go restores the inherited limit in every child unless the program sets one itself.
	limit.Cur = min(localRunnerOpenFiles, limit.Max)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return fmt.Errorf("set the open file limit: %w", err)
	}
	return nil
}
