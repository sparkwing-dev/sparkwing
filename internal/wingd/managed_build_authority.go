package wingd

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
)

func managedBuildRecord(lockPath string) string {
	return strings.TrimSuffix(lockPath, ".lock") + ".sha256"
}

func managedBuildDirectory(lockPath string) string {
	return strings.TrimSuffix(lockPath, ".lock") + ".builds"
}

type managedBuildRole string

const (
	managedController managedBuildRole = "controller"
	managedRestore    managedBuildRole = "restore"
)

func readManagedBuildDigest(lockPath string, role managedBuildRole) (string, error) {
	record, err := fssecure.OpenPrivateConfig(managedBuildRecord(lockPath))
	if err != nil {
		return "", fmt.Errorf("read Sparkwing home authorization: %w", err)
	}
	defer record.Close()
	const digestLength = 2 * sha256.Size
	const recordLength = len("controller ") + digestLength + len("\nrestore ") + digestLength + len("\n")
	raw, err := io.ReadAll(io.LimitReader(record, int64(recordLength+1)))
	if err != nil {
		return "", fmt.Errorf("read Sparkwing home authorization: %w", err)
	}
	lines := strings.Split(string(raw), "\n")
	if len(raw) != recordLength || len(lines) != 3 || lines[2] != "" {
		return "", errors.New("invalid Sparkwing home authorization record")
	}
	var selected string
	for i, expected := range []managedBuildRole{managedController, managedRestore} {
		digest, ok := strings.CutPrefix(lines[i], string(expected)+" ")
		decoded, err := hex.DecodeString(digest)
		if !ok || err != nil || len(decoded) != sha256.Size {
			return "", errors.New("invalid Sparkwing home authorization digest")
		}
		if expected == role {
			selected = hex.EncodeToString(decoded)
		}
	}
	if selected == "" {
		return "", errors.New("invalid Sparkwing home authorization role")
	}
	return selected, nil
}

// PrepareControllerExecutable resolves the retained launch target for a managed home.
func PrepareControllerExecutable(home, executable string) (string, error) {
	layout, err := resolveLayout(home)
	if err != nil {
		return "", err
	}
	path, err := layout.ownershipLock()
	if err != nil {
		return "", err
	}
	managed, err := hasManagedOwnership(path)
	if err != nil || !managed {
		return executable, err
	}
	approved, err := readManagedBuildDigest(path, managedController)
	if err != nil {
		return "", err
	}
	retained, _, err := engine.RetainExecutable(managedBuildDirectory(path), executable, approved)
	return retained, err
}

func (l *processLock) authorizeExecutable(role managedBuildRole) error {
	if l.authority == nil {
		return nil
	}
	approved, err := readManagedBuildDigest(l.authority.Name(), role)
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve the Sparkwing executable: %w", err)
	}
	name := approved
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	expected := filepath.Join(managedBuildDirectory(l.authority.Name()), name)
	if filepath.Clean(executable) != expected {
		return errors.New("executable is not authorized for this Sparkwing home")
	}
	binary, err := os.Open(executable)
	if err != nil {
		return fmt.Errorf("open Sparkwing executable for authorization: %w", err)
	}
	defer binary.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, binary); err != nil {
		return fmt.Errorf("hash Sparkwing executable for authorization: %w", err)
	}
	if hex.EncodeToString(digest.Sum(nil)) != approved {
		return errors.New("executable is not authorized for this Sparkwing home")
	}
	return nil
}

// ActivateManagedBuilds selects both retained binaries while the home is stopped.
func ActivateManagedBuilds(home, controller, restore string) (result error) {
	layout, err := resolveLayout(home)
	if err != nil {
		return err
	}
	if err := layout.ensureDir(); err != nil {
		return err
	}
	lockPath, err := layout.ownershipLock()
	if err != nil {
		return err
	}
	directory := managedBuildDirectory(lockPath)
	retain := func(executable string) (string, error) {
		path, digest, err := engine.RetainExecutable(directory, executable, "")
		if err != nil {
			return "", err
		}
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		return digest, errors.Join(file.Sync(), file.Close())
	}
	controllerDigest, err := retain(controller)
	if err != nil {
		return fmt.Errorf("retain controller for activation: %w", err)
	}
	restoreDigest, err := retain(restore)
	if err != nil {
		return fmt.Errorf("retain restore executable for activation: %w", err)
	}
	if err := syncStateDirectory(directory); err != nil {
		return err
	}
	lock, err := acquireProcessLock(layout)
	if err != nil {
		return err
	}
	if lock == nil {
		return ErrNotElected
	}
	defer func() { result = errors.Join(result, lock.Close()) }()
	currentPath, err := layout.ownershipLock()
	if err != nil {
		return err
	}
	if currentPath != lockPath {
		return errors.New("wingd: home changed during activation")
	}
	if lock.authority == nil {
		lock.authority, err = tryProcessLock(lockPath)
		if err != nil {
			return err
		}
		if lock.authority == nil {
			return ErrNotElected
		}
	}
	record := fmt.Sprintf("controller %s\nrestore %s\n", controllerDigest, restoreDigest)
	return writeAtomicFile(managedBuildRecord(lockPath), []byte(record))
}
