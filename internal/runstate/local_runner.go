package runstate

// LocalRunnerState says whether a local runner process may claim work, as the store and the local API write it.
type LocalRunnerState string

const (
	LocalRunnerRegistered LocalRunnerState = "registered"
	LocalRunnerActive     LocalRunnerState = "active"
	LocalRunnerDraining   LocalRunnerState = "draining"
	LocalRunnerStopped    LocalRunnerState = "stopped"
)

// Known reports whether s is one of the declared states.
func (s LocalRunnerState) Known() bool {
	switch s {
	case LocalRunnerRegistered, LocalRunnerActive, LocalRunnerDraining, LocalRunnerStopped:
		return true
	default:
		return false
	}
}
