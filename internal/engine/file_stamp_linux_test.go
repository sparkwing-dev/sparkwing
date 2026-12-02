package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOnlyExt4VouchesForBytes(t *testing.T) {
	if !trustedFilesystem(ext4Magic) {
		t.Error("ext4 was refused")
	}
	for name, magic := range map[string]uint32{"tmpfs": 0x01021994, "overlayfs": 0x794C7630, "xfs": 0x58465342, "btrfs": 0x9123683E, "zfs": 0x2FC12FC1, "nfs": 0x6969, "smb2": 0xFE534D42, "fuse": 0x65735546, "9p (WSL drives)": 0x01021997, "vfat": 0x4D44} {
		if trustedFilesystem(magic) {
			t.Errorf("%s was trusted", name)
		}
	}
}

func openStampFixture(t *testing.T, dir string) (*os.File, string) {
	t.Helper()
	path := filepath.Join(dir, "engine")
	if err := os.WriteFile(path, []byte("engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file, path
}

func TestRealStamperAppliesTheFilesystemAllowlist(t *testing.T) {
	dirs := []string{t.TempDir()}
	if info, err := os.Stat("/dev/shm"); err == nil && info.IsDir() {
		shm, err := os.MkdirTemp("/dev/shm", "engine-stamp-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(shm) })
		dirs = append(dirs, shm)
	}
	for _, dir := range dirs {
		file, _ := openStampFixture(t, dir)
		magic, ok := filesystemMagic(file)
		if !ok {
			t.Fatalf("%s: filesystem type unreadable", dir)
		}
		_, vouched := openFileStamp(file, time.Now().Add(time.Hour))
		t.Logf("%s: filesystem 0x%X, settled file vouched=%t", dir, magic, vouched)
		if vouched != (magic == ext4Magic) {
			t.Errorf("%s: filesystem 0x%X vouched=%t; only ext4 may", dir, magic, vouched)
		}
	}
}

func TestSettledStampWaitsOutTheTimestampTick(t *testing.T) {
	file, _ := openStampFixture(t, t.TempDir())
	if _, settled := settledStamp(file, time.Now()); settled {
		t.Fatal("a file written this instant vouched for its bytes; a same-tick rewrite would keep its times")
	}
	later := time.Now().Add(time.Hour)
	first, settled := settledStamp(file, later)
	if !settled {
		t.Fatal("a settled file reported no identity")
	}
	if again, _ := settledStamp(file, later); again != first {
		t.Fatalf("identity of an untouched file moved: %+v then %+v", first, again)
	}
}

func TestSettledStampFollowsTheDescriptorNotThePath(t *testing.T) {
	dir := t.TempDir()
	original, path := openStampFixture(t, dir)
	later := time.Now().Add(time.Hour)
	before, _ := settledStamp(original, later)
	if err := os.WriteFile(filepath.Join(dir, "swap"), []byte("engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "swap"), path); err != nil {
		t.Fatal(err)
	}
	if after, _ := settledStamp(original, later); after.device != before.device || after.inode != before.inode {
		t.Fatalf("a path swap moved the open descriptor to another file: %+v then %+v", before, after)
	}
	replaced, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = replaced.Close() }()
	if swapped, _ := settledStamp(replaced, later); swapped == before {
		t.Fatal("a file replaced by rename kept the replaced file's identity")
	}
}

func TestSettledStampMovesOnTruncation(t *testing.T) {
	file, path := openStampFixture(t, t.TempDir())
	later := time.Now().Add(time.Hour)
	before, _ := settledStamp(file, later)
	if err := os.Truncate(path, 3); err != nil {
		t.Fatal(err)
	}
	if after, _ := settledStamp(file, later); after == before {
		t.Fatal("truncation left the identity unchanged")
	}
}
