package procgroup

// ProcessStopped reports whether a process is suspended, as by Ctrl-Z. One that cannot be read is not.
func ProcessStopped(pid int) bool {
	processes, err := darwinSessionProcess("kern.proc.pid", pid)
	return err == nil && len(processes) == 1 && darwinProcessState(processes[0].Proc.P_stat) == "T"
}
