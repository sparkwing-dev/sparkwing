//go:build !windows

package sparks

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The go command reads go.mod under a shared flock on the file, so a writer that
// takes the exclusive one is never seen part way through.
func TestAddReplaceDirectiveNeverShowsGoAHalfWrittenFile(t *testing.T) {
	const header = "module consumer.example\n"
	goMod := filepath.Join(t.TempDir(), "go.mod")
	writeFile(t, goMod, header+"\ngo 1.26.0\n")
	raw, err := os.ReadFile(goMod)
	if err != nil {
		t.Fatal(err)
	}

	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := addReplaceDirective(goMod, raw, "example.com/dep", "./sparks/dep"); err != nil {
				done <- err
				return
			}
		}
	}()

	read := func() string {
		file, err := os.Open(goMod)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	// safety: enough reads that an unlocked rewrite is caught truncated on every run.
	for range 5000 {
		if body := read(); !strings.HasPrefix(body, header) {
			t.Errorf("read a partial go.mod: %q", body)
			break
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
