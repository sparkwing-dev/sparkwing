package engine

import "syscall"

// safety: only APFS and HFS+, whose kernel sets the change time on every write; network and FUSE mounts report
// times another machine or process chose.
func trustedFilesystem(stat *syscall.Statfs_t) bool {
	name := make([]byte, 0, len(stat.Fstypename))
	for _, c := range stat.Fstypename {
		if c == 0 {
			break
		}
		name = append(name, byte(c))
	}
	return string(name) == "apfs" || string(name) == "hfs"
}
