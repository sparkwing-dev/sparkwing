package wingd

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
)

func TestManagedHomeRejectsDifferentExecutableOnRestart(t *testing.T) {
	if home := os.Getenv("SPARKWING_TEST_AUTHORIZATION_HOME"); home != "" {
		stop := errors.New("store factory reached")
		controller, err := NewLocalRuntime(LocalRuntimeConfig{
			Admission: Config{Home: home},
			Open: func(context.Context, string) (LocalController, error) {
				return nil, stop
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		err = controller.Run(t.Context(), LocalStartOptions{
			Home: home, Executable: os.Getenv("SPARKWING_TEST_AUTHORIZATION_CANDIDATE"), Version: "v0.85.0",
		})
		want := os.Getenv("SPARKWING_TEST_AUTHORIZATION_RESULT")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("controller startup = %v, want %q", err, want)
		}
		return
	}

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	current, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	builds := filepath.Join(root, ".home.sparkwing-owner.builds")
	retained, digest, err := engine.RetainExecutable(builds, current, "")
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(root, ".home.sparkwing-owner.sha256")
	authorize := func(t *testing.T, digest string) {
		t.Helper()
		if err := os.WriteFile(record, []byte("controller "+digest+"\nrestore "+digest+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, executable, candidate, result string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestManagedHomeRejectsDifferentExecutableOnRestart$")
		cmd.Env = append(cmd.Environ(),
			"SPARKWING_TEST_AUTHORIZATION_HOME="+home,
			"SPARKWING_TEST_AUTHORIZATION_CANDIDATE="+candidate,
			"SPARKWING_TEST_AUTHORIZATION_RESULT="+result,
		)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("start %s: %v\n%s", executable, err, output)
		}
	}
	const refusal = "executable is not authorized for this Sparkwing home"
	authorize(t, digest)
	t.Run("approved", func(t *testing.T) {
		check(t, retained, retained, "store factory reached")
	})
	t.Run("mutable path with approved option", func(t *testing.T) {
		check(t, current, retained, refusal)
	})
	t.Run("approved path with different bytes", func(t *testing.T) {
		wrong := fmt.Sprintf("%x", sha256.Sum256([]byte("another build")))
		authorize(t, wrong)
		path := filepath.Join(builds, wrong)
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		if err := os.Link(retained, path); err != nil {
			t.Fatal(err)
		}
		check(t, path, path, refusal)
	})
}

func TestManagedActivationReadsBothDigests(t *testing.T) {
	t.Parallel()
	lock := filepath.Join(t.TempDir(), "owner.lock")
	controller := strings.Repeat("a", 64)
	restore := strings.Repeat("b", 64)
	valid := "controller " + controller + "\nrestore " + restore + "\n"
	for name, record := range map[string]string{
		"missing restore": "controller " + controller + "\n",
		"invalid restore": "controller " + controller + "\nrestore " + strings.Repeat("z", 64) + "\n",
		"extra data":      valid + "extra",
	} {
		t.Run(name, func(t *testing.T) {
			if err := writeAtomicFile(managedBuildRecord(lock), []byte(record)); err != nil {
				t.Fatal(err)
			}
			if _, err := readManagedBuildDigest(lock, managedController); err == nil {
				t.Fatal("controller accepted an incomplete activation record")
			}
		})
	}
	if err := writeAtomicFile(managedBuildRecord(lock), []byte(valid)); err != nil {
		t.Fatal(err)
	}
	for role, want := range map[managedBuildRole]string{managedController: controller, managedRestore: restore} {
		if got, err := readManagedBuildDigest(lock, role); err != nil || got != want {
			t.Fatalf("%s digest = %q, %v, want %q", role, got, err, want)
		}
	}
}

func TestManagedHomeRefusesUnauthorizedStandaloneWriter(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	wrong := fmt.Sprintf("%x\n", sha256.Sum256([]byte("different standalone executable")))
	record := filepath.Join(root, ".home.sparkwing-owner.sha256")
	if err := os.WriteFile(record, []byte("controller "+wrong+"restore "+wrong), 0o600); err != nil {
		t.Fatal(err)
	}

	lock, err := AcquireControllerLock(home)
	if lock != nil {
		_ = lock.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "executable is not authorized for this Sparkwing home") {
		t.Fatalf("standalone lock = %v, error = %v, want executable refusal", lock, err)
	}
	if held, err := LockHeld(home); err != nil || held {
		t.Fatalf("rejected writer retained the election: held=%t error=%v", held, err)
	}
}

type managedInstallUnits struct {
	lifecycleUnits
	installed string
	stop      error
}

func (u *managedInstallUnits) InstallController(_ context.Context, options LocalStartOptions) error {
	u.installed = options.Executable
	return u.stop
}

func TestManagedInstallPreparesApprovedExecutableBeforeDraining(t *testing.T) {
	for _, approved := range []bool{true, false} {
		t.Run(fmt.Sprint(approved), func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(root, "home")
			candidate := filepath.Join(root, "mutable-cli")
			contents := []byte("authorized controller")
			digest := fmt.Sprintf("%x", sha256.Sum256(contents))
			if !approved {
				contents = []byte("different controller")
			}
			if err := os.WriteFile(candidate, contents, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".home.sparkwing-owner.sha256"), []byte("controller "+digest+"\nrestore "+digest+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runtime := newLifecycleRuntime()
			stop := errors.New("stop after capturing service executable")
			units := &managedInstallUnits{stop: stop}
			lifecycle := NewLocalLifecycle(runtime, units)
			_, err = lifecycle.InstallController(t.Context(), LocalStartOptions{
				Home: home, Executable: candidate, Version: "v0.85.0",
			})
			if !approved {
				if err == nil || runtime.drains != 0 || units.installed != "" {
					t.Fatalf("unapproved install changed service: drains=%d path=%q error=%v", runtime.drains, units.installed, err)
				}
				return
			}
			if !errors.Is(err, stop) || runtime.drains != 1 || filepath.Dir(units.installed) != filepath.Join(root, ".home.sparkwing-owner.builds") {
				t.Fatalf("approved install: drains=%d path=%q error=%v", runtime.drains, units.installed, err)
			}
		})
	}
}

func TestManagedRefreshKeepsControllerOnRetainedExecutable(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	executable := filepath.Join(root, "sparkwing")
	content := []byte("approved controller")
	if err := os.WriteFile(executable, content, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	record := filepath.Join(root, ".home.sparkwing-owner.sha256")
	if err := os.WriteFile(record, []byte("controller "+digest+"\nrestore "+digest+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	retained, err := PrepareControllerExecutable(home, executable)
	if err != nil {
		t.Fatal(err)
	}
	host := crontimer.Host{
		GOOS: "linux", Home: root, ConfigHome: filepath.Join(root, "config"),
		SparkwingHome: home, Binary: executable, Version: "v1.2.3",
		Exec: func(context.Context, string, ...string) (string, error) { return "", nil },
	}
	manager, err := NewManagedUnitManager(host)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.InstallController(t.Context(), LocalStartOptions{Home: home, Executable: retained, Version: host.Version}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Refresh(t.Context(), LocalStartOptions{Executable: executable, Version: host.Version}); err != nil {
		t.Fatal(err)
	}
	units, err := manager.Inspect(t.Context())
	if err != nil || len(units) != 1 {
		t.Fatalf("inspect controller: units=%+v error=%v", units, err)
	}
	if units[0].Executable != retained {
		t.Fatalf("controller executable = %q, want retained %q", units[0].Executable, retained)
	}
}

func TestUncreatedHomeIgnoresAuthorizationInWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.WriteFile(".sha256", []byte("unrelated file"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "absent", "home")
	executable := filepath.Join(root, "sparkwing")
	got, err := PrepareControllerExecutable(home, executable)
	if err != nil || got != executable {
		t.Fatalf("prepare unmanaged executable = %q, %v; want %q", got, err, executable)
	}
}

func TestActivationPreservesSelectedBuildsWhileHomeIsOwned(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	controller, restore := filepath.Join(root, "controller"), filepath.Join(root, "restore")
	for _, path := range []string{controller, restore} {
		if err := os.WriteFile(path, []byte(filepath.Base(path)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := ActivateManagedBuilds(home, controller, restore); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(root, ".home.sparkwing-owner.lock")
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("first activation did not establish stable ownership: %v", err)
	}
	recordPath := managedBuildRecord(lockPath)
	record, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	assertUnchanged := func() {
		t.Helper()
		current, err := os.ReadFile(recordPath)
		if err != nil || string(current) != string(record) {
			t.Fatalf("rejected activation changed the record: %q, %v", current, err)
		}
	}
	owner, err := acquireTestOwnership(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	changed := filepath.Join(root, "new-controller")
	if err := os.WriteFile(changed, []byte("new controller"), 0o700); err != nil {
		t.Fatal(err)
	}
	activationErr := ActivateManagedBuilds(home, changed, restore)
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(activationErr, ErrNotElected) {
		t.Fatalf("activation with a live owner = %v, want ownership refusal", activationErr)
	}
	assertUnchanged()
	if err := ActivateManagedBuilds(home, changed, filepath.Join(root, "missing-restore")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("activation with a missing restore executable = %v, want a missing-file error", err)
	}
	assertUnchanged()
	if err := ActivateManagedBuilds(home, changed, restore); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x", sha256.Sum256([]byte("new controller")))
	if got, err := readManagedBuildDigest(lockPath, managedController); err != nil || got != want {
		t.Fatalf("controller after retry = %q, %v, want %q", got, err, want)
	}
}

func TestFailedFirstActivationLeavesHomeUnmanaged(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	controller, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := ActivateManagedBuilds(home, controller, filepath.Join(root, "missing-restore")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("activation with missing restore = %v, want missing-file error", err)
	}
	lock, err := AcquireControllerLock(home)
	if err != nil {
		t.Fatalf("failed activation blocked the unmanaged controller: %v", err)
	}
	t.Cleanup(func() { _ = lock.Close() })
}
