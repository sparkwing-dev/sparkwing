//go:build !windows

package sparks

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestAddReplaceDirectiveNeverShowsGoAHalfWrittenFile(t *testing.T) {
	// safety: go reads go.mod under a shared flock on the file, so the reads below take one too.
	const header = "module consumer.example\n"
	goMod := filepath.Join(t.TempDir(), "go.mod")
	writeFile(t, goMod, header+"\ngo 1.26.0\n")
	project := lockProject(t, filepath.Dir(goMod))

	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := addReplaceDirective(t.Context(), project, "example.com/dep", "./sparks/dep"); err != nil {
				done <- err
				return
			}
		}
	}()

	// safety: enough reads that an unlocked rewrite is caught truncated on every run.
	for range 5000 {
		if body := readAsGo(t, goMod); !strings.HasPrefix(body, header) {
			t.Errorf("read a partial go.mod: %q", body)
			break
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInstallVendoredKeepsAnEditGoMakesWhileItWaits(t *testing.T) {
	sparkwingDir := filepath.Join(t.TempDir(), ".sparkwing")
	goMod := filepath.Join(sparkwingDir, "go.mod")
	const original = "module consumer.example\n\ngo 1.26.0\n"
	writeFile(t, goMod, original)
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "go.mod"), "module example.com/dep\n\ngo 1.26.0\n")
	t.Setenv("PATH", t.TempDir())

	file, err := os.OpenFile(goMod, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	project := lockProject(t, sparkwingDir)
	done := make(chan error, 1)
	go func() {
		done <- installVendored(t.Context(), project, "example.com/dep", src, filepath.Join(sparkwingDir, "sparks", "dep"), "./sparks/dep")
	}()
	waitForFileLock(t, done)
	if _, err := file.WriteAt([]byte("\nreplace example.com/other => ./other\n"), int64(len(original))); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("installVendored = %v, want only the tidy to fail, for want of go", err)
	}

	body, err := os.ReadFile(goMod)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"example.com/other => ./other", "example.com/dep => ./sparks/dep"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("go.mod lacks %q:\n%s", want, body)
		}
	}
}

func waitForFileLock(t *testing.T, done <-chan error) {
	t.Helper()
	stacks := make([]byte, 1<<20)
	for !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("userconfig.flockWait(")) {
		select {
		case err := <-done:
			t.Fatalf("finished without waiting for the file lock: %v", err)
		default:
			runtime.Gosched()
		}
	}
}

func readAsGo(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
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
