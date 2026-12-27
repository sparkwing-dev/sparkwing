//go:build !windows

package sparks

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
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
