package wingd

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestControllerLockSurvivesHomeReplacement(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	provisionManagedTestHome(t, root)
	first, err := acquireTestOwnership(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if err := os.Rename(home, filepath.Join(root, "old-home")); err != nil {
		t.Fatal(err)
	}
	state, err := PrepareDaemonSocket(home)
	if err != nil || state != SocketPreparationElectionHeld {
		t.Fatalf("socket preparation while the old owner is alive = %v, %v", state, err)
	}
	assertActiveOwnerRefusesReplacement(t, home, first.Close)
}

func TestControllerLockSurvivesDatabaseReplacement(t *testing.T) {
	home := t.TempDir()
	db := filepath.Join(home, "state.db")
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := AcquireControllerLock(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if err := os.Rename(db, db+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireControllerLock(home)
	if err == nil {
		_ = second.Close()
		t.Fatal("second controller acquired the home after only the database was replaced")
	}
}

func TestControllerLockDoesNotDisplaceLegacyOwner(t *testing.T) {
	home := t.TempDir()
	l, err := resolveLayout(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.ensureDir(); err != nil {
		t.Fatal(err)
	}
	legacy, err := tryProcessLock(l.lock)
	if err != nil || legacy == nil {
		t.Fatalf("legacy lock = %v, error = %v", legacy, err)
	}
	t.Cleanup(func() { _ = legacy.Close() })
	if second, err := AcquireControllerLock(home); err == nil {
		_ = second.Close()
		t.Fatal("second controller overlapped a legacy owner")
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := AcquireControllerLock(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Close() })
}

func TestControllerLockSurvivesReplacementThroughHomeAlias(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	provisionManagedTestHome(t, root)
	alias := filepath.Join(root, "alias")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, alias); err != nil {
		t.Skipf("cannot create a home alias: %v", err)
	}
	first, err := acquireTestOwnership(alias)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if err := os.Rename(home, filepath.Join(root, "old-home")); err != nil {
		t.Fatal(err)
	}
	assertActiveOwnerRefusesReplacement(t, home, first.Close)
}

func assertActiveOwnerRefusesReplacement(t *testing.T, home string, release func() error) {
	t.Helper()
	second, err := acquireTestOwnership(home)
	if second != nil {
		_ = second.Close()
	}
	if !errors.Is(err, ErrNotElected) {
		t.Fatalf("replacement acquisition = %v, want ownership refusal", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	next, err := acquireTestOwnership(home)
	if err != nil {
		t.Fatalf("acquire after owner released: %v", err)
	}
	t.Cleanup(func() { _ = next.Close() })
}

func TestUnmanagedHomeKeepsItsExistingLockLocation(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	lock, err := AcquireControllerLock(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if _, err := os.Lstat(filepath.Join(root, ".home.sparkwing-owner.lock")); !os.IsNotExist(err) {
		t.Fatalf("unmanaged startup created a sibling lock: %v", err)
	}
}

func provisionManagedTestHome(t *testing.T, root string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf("controller %[1]x\nrestore %[1]x\n", sha256.Sum256(body))
	if err := os.WriteFile(filepath.Join(root, ".home.sparkwing-owner.sha256"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
}

func acquireTestOwnership(home string) (*processLock, error) {
	l, err := resolveLayout(home)
	if err != nil {
		return nil, err
	}
	lock, err := acquireProcessLock(l)
	if err == nil && lock == nil {
		return nil, ErrNotElected
	}
	return lock, err
}

func TestManagedStartClaimSurvivesHomeReplacement(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	provisionManagedTestHome(t, root)
	release, claimed, err := ClaimDaemonStart(home)
	if err != nil || !claimed {
		t.Fatalf("claim startup: claimed=%t error=%v", claimed, err)
	}
	t.Cleanup(release)
	if err := os.Rename(home, filepath.Join(root, "old-home")); err != nil {
		t.Fatal(err)
	}
	pending, err := StartPending(home)
	if err != nil {
		t.Fatal(err)
	}
	next, claimed, err := ClaimDaemonStart(home)
	if next != nil {
		next()
	}
	if err != nil || claimed || !pending {
		t.Fatalf("replacement home: pending=%t duplicate claim=%t error=%v", pending, claimed, err)
	}
	release()
	next, claimed, err = ClaimDaemonStart(home)
	if err != nil || !claimed {
		t.Fatalf("claim after interrupted start releases: claimed=%t error=%v", claimed, err)
	}
	t.Cleanup(next)
}
