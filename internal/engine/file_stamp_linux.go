package engine

import "syscall"

const (
	ext4Magic    = 0xEF53
	xfsMagic     = 0x58465342
	btrfsMagic   = 0x9123683E
	tmpfsMagic   = 0x01021994
	overlayMagic = 0x794C7630
	zfsMagic     = 0x2FC12FC1
)

// safety: only local filesystems whose kernel driver sets the change time on every write and keeps inode numbers
// stable; network, FUSE and 9p mounts (including WSL drive mounts) report times another machine or process chose.
func trustedFilesystem(stat *syscall.Statfs_t) bool {
	switch uint32(stat.Type) {
	case ext4Magic, xfsMagic, btrfsMagic, tmpfsMagic, overlayMagic, zfsMagic:
		return true
	}
	return false
}
