//go:build !linux && !darwin

package engine

import (
	"os"
	"time"
)

// safety: Windows lets any process holding write-attribute access set a file's change time, so no timestamp it
// reports proves the bytes were left alone; this platform, like the BSDs, hashes the engine on every check.
func openFileStamp(*os.File, time.Time) (fileStamp, bool) { return fileStamp{}, false }
