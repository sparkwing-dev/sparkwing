package engine

import (
	"os"
	"syscall"
	"time"
)

const ext4Magic = 0xEF53

// safety: the ext family alone is allowed: ext2, ext3 and ext4 share this number, ext4 was checked with the real
// stamper, and the others are admitted on that basis. tmpfs never times writes through a shared mapping, overlayfs
// hides the filesystem beneath it, and XFS, Btrfs and ZFS are unverified.
func trustedFilesystem(magic uint32) bool {
	return magic == ext4Magic
}

func openFileStamp(file *os.File, now time.Time) (fileStamp, bool) {
	stamp, settled := settledStamp(file, now)
	if !settled {
		return fileStamp{}, false
	}
	magic, ok := filesystemMagic(file)
	if !ok || !trustedFilesystem(magic) {
		return fileStamp{}, false
	}
	return stamp, true
}

// safety: the identity comes from the open descriptor, never the path, so a path swapped after the open cannot
// lend its identity to the bytes read.
func settledStamp(file *os.File, now time.Time) (fileStamp, bool) {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fileStamp{}, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileStamp{}, false
	}
	changed := changeTime(stat)
	if now.Sub(changed) < stampSettle || now.Sub(info.ModTime()) < stampSettle {
		return fileStamp{}, false
	}
	return fileStamp{device: int64(stat.Dev), inode: stat.Ino, size: info.Size(), modified: info.ModTime().UnixNano(), changed: changed.UnixNano()}, true
}

func filesystemMagic(file *os.File) (uint32, bool) {
	conn, err := file.SyscallConn()
	if err != nil {
		return 0, false
	}
	var stat syscall.Statfs_t
	var statErr error
	if err := conn.Control(func(fd uintptr) { statErr = syscall.Fstatfs(int(fd), &stat) }); err != nil || statErr != nil {
		return 0, false
	}
	return uint32(stat.Type), true
}
