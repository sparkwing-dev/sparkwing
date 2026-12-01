package fssecure

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestExclusiveCreateRemovesTheFileWhenTighteningFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private")
	failure := errors.New("tighten failed")
	if _, err := openTightened(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, func(*os.File) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("error=%v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed exclusive create left its file: %v", err)
	}
	retry, err := OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		t.Fatalf("retry after a failed create: %v", err)
	}
	if err := retry.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenWithoutExclusiveCreateKeepsTheFileWhenTighteningFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("tighten failed")
	if _, err := openTightened(path, os.O_WRONLY|os.O_CREATE, func(*os.File) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("error=%v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Fatalf("existing file changed: %q (%v)", data, err)
	}
}
