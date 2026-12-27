//go:build !windows

package sparks

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func TestOverlayKeepsAGitignoreLineAddedByTheHoldingCommand(t *testing.T) {
	root := t.TempDir()
	sparkwingDir := filepath.Join(root, ".sparkwing")
	ignore := filepath.Join(sparkwingDir, ".gitignore")
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"), "module consumer.example\n\ngo 1.26.0\n")

	unlock := holdProject(t, root)
	finished, done := overlayWhileHeld(t, sparkwingDir)
	if finished {
		t.Fatalf("edited .gitignore while another command held the project: %v", <-done)
	}
	writeFile(t, ignore, "sparkwing-pipeline\n")
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	body, err := os.ReadFile(ignore)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"sparkwing-pipeline", OverlayModfileName, overlaySumfileName} {
		if !gitignoreContains(string(body), line) {
			t.Errorf(".gitignore lacks %q:\n%s", line, body)
		}
	}
}

func TestOverlayNeedingNoGitignoreEditDoesNotWaitForTheHoldingCommand(t *testing.T) {
	root := t.TempDir()
	sparkwingDir := filepath.Join(root, ".sparkwing")
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"), "module consumer.example\n\ngo 1.26.0\n")
	writeFile(t, filepath.Join(sparkwingDir, ".gitignore"), OverlayModfileName+"\n"+overlaySumfileName+"\n")

	holdProject(t, root)
	finished, done := overlayWhileHeld(t, sparkwingDir)

	if !finished {
		t.Fatal("waited for the project with nothing to add to .gitignore")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func holdProject(t *testing.T, root string) (release func()) {
	t.Helper()
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_UN); err != nil {
			t.Fatal(err)
		}
	}
}

func overlayWhileHeld(t *testing.T, sparkwingDir string) (finished bool, done <-chan error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = writer
	t.Cleanup(func() { os.Stderr = original })
	result := make(chan error, 1)
	go func() {
		_, err := writeOverlay(context.Background(), sparkwingDir, nil)
		result <- err
		_ = writer.Close()
	}()
	return !bufio.NewScanner(reader).Scan(), result
}

func TestOverlayRewriteNeverShowsGoAHalfWrittenModfile(t *testing.T) {
	sparkwingDir := filepath.Join(t.TempDir(), ".sparkwing")
	overlay := filepath.Join(sparkwingDir, OverlayModfileName)
	// safety: two bodies, because an overlay that already matches go.mod is not rewritten.
	bodies := []string{"module consumer.example\n\ngo 1.26.0\n", "module consumer.example\n\ngo 1.27.0\n"}
	rewrite := func(i int) error {
		if err := os.WriteFile(filepath.Join(sparkwingDir, "go.mod"), []byte(bodies[i%len(bodies)]), 0o644); err != nil {
			return err
		}
		_, err := writeOverlay(context.Background(), sparkwingDir, nil)
		return err
	}
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"), bodies[0])
	if err := rewrite(0); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for i := 1; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := rewrite(i); err != nil {
				done <- err
				return
			}
		}
	}()
	// safety: enough reads that a truncating rewrite is caught on every run.
	for range 5000 {
		if body := readAsGo(t, overlay); !slices.Contains(bodies, body) {
			t.Errorf("read a partial overlay: %q", body)
			break
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestOverlayKeepsChecksumsGoWritesBesideIt(t *testing.T) {
	sparkwingDir := filepath.Join(t.TempDir(), ".sparkwing")
	overlay, sum := filepath.Join(sparkwingDir, OverlayModfileName), filepath.Join(sparkwingDir, overlaySumfileName)
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"), "module consumer.example\n\ngo 1.26.0\n")
	const checksums = "example.com/dep v1.0.0 h1:fixture=\n"
	// safety: enough rounds that a create which truncates loses the checksums on nearly every run.
	for range 2000 {
		for _, path := range []string{overlay, sum} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
		done := make(chan error, 1)
		go func() {
			file, err := os.OpenFile(sum, os.O_RDWR|os.O_CREATE, 0o644)
			if err == nil {
				_, err = file.WriteString(checksums)
				err = errors.Join(err, file.Close())
			}
			done <- err
		}()
		if _, err := writeOverlay(t.Context(), sparkwingDir, nil); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(sum); err != nil || string(body) != checksums {
			t.Fatalf("%s = %q, %v; want the checksums go wrote", overlaySumfileName, body, err)
		}
	}
}

func TestOverlayReplacesGitignoreInsteadOfRewritingIt(t *testing.T) {
	sparkwingDir := filepath.Join(t.TempDir(), ".sparkwing")
	ignore := filepath.Join(sparkwingDir, ".gitignore")
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"), "module consumer.example\n\ngo 1.26.0\n")
	writeFile(t, ignore, "sparkwing-pipeline\n")
	// safety: a reader that opened the file before the edit stands in for one in the middle of reading it.
	reader, err := os.Open(ignore)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	if _, err := writeOverlay(t.Context(), sparkwingDir, nil); err != nil {
		t.Fatal(err)
	}

	if body, err := io.ReadAll(reader); err != nil || string(body) != "sparkwing-pipeline\n" {
		t.Errorf("a reader already in .gitignore saw %q, %v; want the file it opened", body, err)
	}
	if body, err := os.ReadFile(ignore); err != nil || !gitignoreContains(string(body), OverlayModfileName) {
		t.Errorf(".gitignore = %q, %v; want the overlay ignored", body, err)
	}
}
