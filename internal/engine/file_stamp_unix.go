//go:build linux || darwin

package engine

import (
	"os"
	"syscall"
	"time"
)

// safety: the identity comes from the open descriptor, never the path, so a path swapped after the open cannot
// lend its identity to the bytes read.
func openFileStamp(file *os.File, now time.Time) (fileStamp, bool) {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fileStamp{}, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileStamp{}, false
	}
	changed := changeTime(stat)
	if now.Sub(changed) < stampSettle || now.Sub(info.ModTime()) < stampSettle || !kernelTimedFilesystem(file) {
		return fileStamp{}, false
	}
	return fileStamp{device: uint64(stat.Dev), inode: stat.Ino, size: info.Size(), modified: info.ModTime().UnixNano(), changed: changed.UnixNano()}, true
}

func kernelTimedFilesystem(file *os.File) bool {
	conn, err := file.SyscallConn()
	if err != nil {
		return false
	}
	var stat syscall.Statfs_t
	var statErr error
	if err := conn.Control(func(fd uintptr) { statErr = syscall.Fstatfs(int(fd), &stat) }); err != nil || statErr != nil {
		return false
	}
	return trustedFilesystem(&stat)
}
