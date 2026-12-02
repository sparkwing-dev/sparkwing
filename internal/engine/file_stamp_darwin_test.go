package engine

import (
	"syscall"
	"testing"
)

func darwinStatfs(name string) *syscall.Statfs_t {
	var stat syscall.Statfs_t
	for i := range len(name) {
		stat.Fstypename[i] = int8(name[i])
	}
	return &stat
}

func TestOnlyKernelTimedDarwinFilesystemsVouchForBytes(t *testing.T) {
	for _, name := range []string{"apfs", "hfs"} {
		if !trustedFilesystem(darwinStatfs(name)) {
			t.Errorf("%s was refused", name)
		}
	}
	for _, name := range []string{"nfs", "smbfs", "macfuse", "msdos", "exfat", "apfsx"} {
		if trustedFilesystem(darwinStatfs(name)) {
			t.Errorf("%s was trusted", name)
		}
	}
}
