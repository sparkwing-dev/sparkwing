package engine

import (
	"syscall"
	"testing"
)

func TestOnlyKernelTimedLinuxFilesystemsVouchForBytes(t *testing.T) {
	for name, magic := range map[string]int64{"ext4": 0xEF53, "xfs": 0x58465342, "btrfs": 0x9123683E, "tmpfs": 0x01021994, "overlayfs": 0x794C7630, "zfs": 0x2FC12FC1} {
		if !trustedFilesystem(&syscall.Statfs_t{Type: magic}) {
			t.Errorf("%s was refused", name)
		}
	}
	for name, magic := range map[string]int64{"nfs": 0x6969, "smb2": 0xFE534D42, "cifs": 0xFF534D42, "fuse": 0x65735546, "9p (WSL drives)": 0x01021997, "vfat": 0x4D44} {
		if trustedFilesystem(&syscall.Statfs_t{Type: magic}) {
			t.Errorf("%s was trusted", name)
		}
	}
}
