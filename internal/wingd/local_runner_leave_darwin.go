package wingd

import (
	"os"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
)

// LocalRunnerOwnedByLaunchd reports whether launchd started this process as the named runner.
func LocalRunnerOwnedByLaunchd(home, id string) bool {
	return os.Getenv("XPC_SERVICE_NAME") == LocalRunnerServiceName(home, id)
}

// LeaveLaunchd ends this runner by removing its launchd entry. launchd keeps an exited job's entry, with
// the environment the runner captured, until logout. It returns only on failure.
func LeaveLaunchd(home, id string) error {
	// safety: launchd kills a job as it removes it, so this must be the process's last act, not a child it waits for.
	return procenv.Replace("/bin/launchctl", []string{"launchctl", "remove", LocalRunnerServiceName(home, id)}, os.Environ())
}
