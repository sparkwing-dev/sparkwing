package procgroup

import (
	"os"
	"path/filepath"
	"strconv"
)

// ProcessStopped reports whether a process is suspended, as by Ctrl-Z or a debugger. One that cannot be read is not.
func ProcessStopped(pid int) bool {
	stat, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	process, err := parseProcStat(string(stat), false)
	return err == nil && (process.State == "T" || process.State == "t")
}
