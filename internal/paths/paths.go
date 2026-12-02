package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
)

type Paths struct {
	Root string
}

func DefaultPaths() (Paths, error) {
	if root := os.Getenv("SPARKWING_HOME"); root != "" {
		return PathsAt(root), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	return PathsAt(filepath.Join(home, ".sparkwing")), nil
}

// HomeSource names where DefaultPaths finds the home: "SPARKWING_HOME" when
// that variable is set, otherwise "default" for ~/.sparkwing.
func HomeSource() string {
	if os.Getenv("SPARKWING_HOME") != "" {
		return "SPARKWING_HOME"
	}
	return "default"
}

// StateDirs lists every directory that may hold runtime state: the home in
// use and the default ~/.sparkwing, which keeps an earlier home's state after
// SPARKWING_HOME moves the home elsewhere.
func StateDirs() []string {
	var dirs []string
	if p, err := DefaultPaths(); err == nil {
		dirs = append(dirs, filepath.Clean(p.Root))
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".sparkwing"))
	}
	return dirs
}

// IsOperatorHome reports whether p is the operator's own ~/.sparkwing rather
// than a home that SPARKWING_HOME or a caller redirected elsewhere.
func (p Paths) IsOperatorHome() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	return p.IsDefaultForHome(home)
}

// IsDefaultForHome reports whether p is the default state directory beneath userHome.
func (p Paths) IsDefaultForHome(userHome string) bool {
	if userHome == "" {
		return false
	}
	root, defaultRoot := filepath.Clean(p.Root), filepath.Join(userHome, ".sparkwing")
	actual, actualErr := os.Stat(root)
	expected, expectedErr := os.Stat(defaultRoot)
	if actualErr == nil && expectedErr == nil {
		return os.SameFile(actual, expected)
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(root, defaultRoot)
	}
	return root == defaultRoot
}

// SandboxHome reports the sparkwing home in use when it is not the operator's
// own ~/.sparkwing, so a caller can refuse to write outside it. A
// SPARKWING_HOME redirect answers true, because it is not the home whose state
// the operator keeps.
func SandboxHome() (string, bool) {
	p, err := DefaultPaths()
	if err != nil || p.Root == "" || p.IsOperatorHome() {
		return "", false
	}
	return p.Root, true
}

func PathsAt(root string) Paths { return Paths{Root: root} }

func (p Paths) StateDB() string { return filepath.Join(p.Root, "state.db") }

// SessionLedgerDir holds one record per step command still running, written
// by the node that started it, so a sweep can end sessions whose node died
// without reaping them.
func (p Paths) SessionLedgerDir() string { return filepath.Join(p.Root, "sessions") }

func (p Paths) versionStampDir() string { return filepath.Join(p.Root, "last-version.d") }

func (p Paths) VersionStampFile(key string) string {
	return filepath.Join(p.versionStampDir(), key)
}

func (p Paths) RunsDir() string { return filepath.Join(p.Root, "runs") }

func (p Paths) RunDir(runID string) string {
	return filepath.Join(p.RunsDir(), runID)
}

func (p Paths) ensureRunDir(runID string) error {
	if err := p.EnsureRoot(); err != nil {
		return err
	}
	if err := fssecure.EnsureDir(p.RunsDir()); err != nil {
		return err
	}
	return fssecure.EnsureDir(p.RunDir(runID))
}

func (p Paths) EnsureRoot() error {
	return fssecure.EnsureDir(p.Root)
}
