//go:build linux || darwin

package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openStampFixture(t *testing.T, path string, body []byte) *os.File {
	t.Helper()
	if err := os.WriteFile(path, body, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if !kernelTimedFilesystem(file) {
		t.Skip("the test directory's filesystem is outside the identity allowlist")
	}
	return file
}

func TestOpenFileStampWaitsOutTheTimestampTick(t *testing.T) {
	file := openStampFixture(t, filepath.Join(t.TempDir(), "engine"), []byte("engine"))
	if _, settled := openFileStamp(file, time.Now()); settled {
		t.Fatal("a file written this instant vouched for its bytes; a same-tick rewrite would keep its times")
	}
	later := time.Now().Add(time.Hour)
	first, settled := openFileStamp(file, later)
	if !settled {
		t.Fatal("a settled file on an allowlisted filesystem reported no identity")
	}
	if again, _ := openFileStamp(file, later); again != first {
		t.Fatalf("identity of an untouched file moved: %+v then %+v", first, again)
	}
}

func TestOpenFileStampFollowsTheDescriptorNotThePath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "engine")
	original := openStampFixture(t, path, []byte("engine"))
	later := time.Now().Add(time.Hour)
	before, _ := openFileStamp(original, later)
	if err := os.WriteFile(filepath.Join(dir, "swap"), []byte("engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "swap"), path); err != nil {
		t.Fatal(err)
	}
	if after, _ := openFileStamp(original, later); after.device != before.device || after.inode != before.inode {
		t.Fatalf("a path swap moved the open descriptor to another file: %+v then %+v", before, after)
	}
	replaced, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = replaced.Close() }()
	if swapped, _ := openFileStamp(replaced, later); swapped == before {
		t.Fatal("a file replaced by rename kept the replaced file's identity")
	}
}

func TestOpenFileStampMovesOnTruncation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "engine")
	file := openStampFixture(t, path, []byte("engine"))
	later := time.Now().Add(time.Hour)
	before, _ := openFileStamp(file, later)
	if err := os.Truncate(path, 3); err != nil {
		t.Fatal(err)
	}
	if after, _ := openFileStamp(file, later); after == before {
		t.Fatal("truncation left the identity unchanged")
	}
}
