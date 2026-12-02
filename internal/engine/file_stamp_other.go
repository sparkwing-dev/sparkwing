//go:build !linux

package engine

import (
	"os"
	"time"
)

// safety: only Linux ext4 has been checked to time every write the stamp relies on. Windows also lets any process
// with write-attribute access set a file's change time, so these platforms hash the engine on every check.
func openFileStamp(*os.File, time.Time) (fileStamp, bool) { return fileStamp{}, false }
