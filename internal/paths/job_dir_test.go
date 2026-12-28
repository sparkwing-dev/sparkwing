package paths

import (
	"crypto/sha256"
	"encoding/hex"
	"math/rand"
	"strings"
	"testing"
	"testing/quick"
)

func hashedJobDir(jobID string) string {
	sum := sha256.Sum256([]byte(jobID))
	return "_h" + hex.EncodeToString(sum[:])
}

func TestJobDirNameKeepsEveryStorableEscapedName(t *testing.T) {
	for jobID, want := range map[string]string{
		"build":                        "build",
		"build-linux.2":                "build-linux.2",
		"build/linux":                  "build_2flinux",
		"unit_tests":                   "unit_5ftests",
		".hidden/a_b c":                "_2ehidden_2fa_5fb_20c",
		"-":                            "-",
		"é":                            "_c3_a9",
		"É":                            "_c3_89",
		"ends with a space ":           "ends_20with_20a_20space_20",
		"a:b*c?":                       "a_3ab_2ac_3f",
		"con/fig":                      "con_2ffig",
		"console":                      "console",
		"com":                          "com",
		"com10":                        "com10",
		"comx":                         "comx",
		"build.con":                    "build.con",
		strings.Repeat("a", 255):       strings.Repeat("a", 255),
		strings.Repeat("_", 85):        strings.Repeat("_5f", 85),
		"_h" + strings.Repeat("0", 64): "_5fh" + strings.Repeat("0", 64),
	} {
		if got := JobDirName(jobID); got != want {
			t.Errorf("JobDirName(%.40q) = %.80q, want %.80q", jobID, got, want)
		}
	}
}

func TestJobDirNameHashesNamesAFilesystemCannotKeepApart(t *testing.T) {
	for _, jobID := range []string{
		"Build", "build/Linux", "BUILD", strings.Repeat("a", 256), strings.Repeat("a", 5000), strings.Repeat("_", 86),
		"v1.", "a..", "con", "prn", "aux", "nul", "com0", "com1", "lpt9", "nul.txt", "com1.log.old",
	} {
		if got, want := JobDirName(jobID), hashedJobDir(jobID); got != want {
			t.Errorf("JobDirName(%.40q) = %.80q, want %q", jobID, got, want)
		}
	}
}

// Every name must hold on each filesystem at once: plain file-name characters, none that case folding or Unicode
// normalization changes, and never the name of another job.
func TestJobDirNamesAreStorableAndDistinct(t *testing.T) {
	const alphabet = "abhABH019._-/ é\u0130\u212a\x00\xff"
	seen := map[string]string{}
	check := func(jobID string) bool {
		name := JobDirName(jobID)
		if name == "" || len(name) > 255 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-._") != "" || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
			t.Logf("JobDirName(%.60q) = %.80q is not storable everywhere", jobID, name)
			return false
		}
		if other, taken := seen[name]; taken && other != jobID {
			t.Logf("jobs %.60q and %.60q share %.80q", other, jobID, name)
			return false
		}
		seen[name] = jobID
		return true
	}
	property := func(seed int64, size uint16) bool {
		random := rand.New(rand.NewSource(seed))
		raw := make([]byte, 1+int(size)%400)
		for i := range raw {
			raw[i] = alphabet[random.Intn(len(alphabet))]
		}
		short := string(raw[:min(len(raw), 1+len(raw)%4)])
		for _, jobID := range []string{string(raw), short, strings.ToLower(short), strings.ToUpper(short), EscapeJobID(short), JobDirName(short)} {
			if !check(jobID) {
				return false
			}
		}
		return true
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 20000}); err != nil {
		t.Fatal(err)
	}
}
