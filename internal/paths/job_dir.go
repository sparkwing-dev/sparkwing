package paths

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// safety: 255 bytes, because ext4, APFS and NTFS refuse a longer file name.
const maxFileName = 255

// JobDirName names the directory that holds one job's files. Every job ID gets a name that Linux, macOS and Windows
// filesystems store, and two job IDs never get names that differ only by letter case.
func JobDirName(jobID string) string {
	name := EscapeJobID(jobID)
	if len(name) <= maxFileName && name == strings.ToLower(name) && !strings.HasSuffix(name, ".") && !windowsDevice(name) {
		return name
	}
	sum := sha256.Sum256([]byte(jobID))
	// safety: EscapeJobID follows every "_" with two hex digits, so "_h" cannot start another job's escaped name.
	return "_h" + hex.EncodeToString(sum[:])
}

// EscapeJobID writes a job ID in the characters A-Z, a-z, 0-9, "-", "." and "_", distinctly for each ID. The result
// can be longer than a file name may be and can differ from another only by letter case; JobDirName does neither.
func EscapeJobID(jobID string) string {
	var b strings.Builder
	for i := 0; i < len(jobID); i++ {
		c := jobID[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.' && i > 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	return b.String()
}

// safety: Windows opens a device instead of a file for these names, whatever follows the first dot.
func windowsDevice(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	switch base {
	case "con", "prn", "aux", "nul":
		return true
	}
	port, isPort := strings.CutPrefix(base, "com")
	if !isPort {
		port, isPort = strings.CutPrefix(base, "lpt")
	}
	return isPort && len(port) == 1 && port[0] >= '0' && port[0] <= '9'
}
