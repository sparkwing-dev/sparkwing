//go:build !darwin && !linux

package procgroup

// ProcessStopped reports false, because this platform has no suspended state to read.
func ProcessStopped(int) bool { return false }
