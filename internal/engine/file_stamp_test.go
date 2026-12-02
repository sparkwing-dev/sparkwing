package engine

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
)

// hack: a fixed identity that ignores edits shows whether a check read the bytes: edits pass only unread.
type fakeStamps struct {
	mu      sync.Mutex
	stamp   fileStamp
	settled bool
}

func newFakeStamps() *fakeStamps {
	return &fakeStamps{stamp: fileStamp{device: 1, inode: 2, size: 3, modified: 4, changed: 5}, settled: true}
}

func (f *fakeStamps) stamper(*os.File) (fileStamp, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stamp, f.settled
}

func (f *fakeStamps) set(change func(*fileStamp, *bool)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.stamp, &f.settled)
}

var nativeEngine = releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}

func flipLastByte(t *testing.T, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)-1] ^= 1
	if err := os.WriteFile(path, body, 0o700); err != nil {
		t.Fatal(err)
	}
}

func verifiedCachedRelease(t *testing.T) (*Resolver, Resolved, *fakeStamps) {
	t.Helper()
	t.Setenv("SPARKWING_ENGINE_FULL_VERIFY", "")
	r, transport, key, _, _ := fixtureResolver(t)
	stamps := newFakeStamps()
	r.stamp = stamps.stamper
	target := nativeEngine
	pin := engineid.Pin{SDK: engineid.GoSDK, Version: "v0.10.2"}
	transport.release(t, pin.Version, target, signedBundle(t, key, pin.Version, target, fixtureExecutable(t, pin.Version, target)))
	selected, err := r.Resolve(t.Context(), pin, target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(t.Context(), selected.Identity, target); err != nil {
		t.Fatal(err)
	}
	return r, selected, stamps
}

func TestCachedEngineSkipsRehashWhileItsIdentityHolds(t *testing.T) {
	r, selected, _ := verifiedCachedRelease(t)
	flipLastByte(t, selected.Executable)
	if _, err := r.Ensure(t.Context(), selected.Identity, selected.Target); err != nil {
		t.Fatalf("an unchanged identity must skip the rehash, so the edited bytes go unread: %v", err)
	}
	if err := selected.verifyInstalledEngine(t.Context()); err != nil {
		t.Fatalf("SDK installation rehashed an unchanged identity: %v", err)
	}
}

func TestCachedEngineRehashesWhenItsIdentityMoves(t *testing.T) {
	for name, change := range map[string]func(*fileStamp, *bool){
		"rewritten in place":           func(s *fileStamp, _ *bool) { s.modified++; s.changed++ },
		"modification time restored":   func(s *fileStamp, _ *bool) { s.changed++ },
		"replaced by rename":           func(s *fileStamp, _ *bool) { s.inode++; s.changed++ },
		"moved to another device":      func(s *fileStamp, _ *bool) { s.device++ },
		"truncated":                    func(s *fileStamp, _ *bool) { s.size--; s.changed++ },
		"changed within the same tick": func(_ *fileStamp, settled *bool) { *settled = false },
		"identity unavailable":         func(_ *fileStamp, settled *bool) { *settled = false },
	} {
		t.Run(name, func(t *testing.T) {
			r, selected, stamps := verifiedCachedRelease(t)
			stamps.set(change)
			flipLastByte(t, selected.Executable)
			_, err := r.Ensure(t.Context(), selected.Identity, selected.Target)
			requireCode(t, err, hosterr.IntegrityFailure)
		})
	}
}

func TestCachedEngineRehashesUnderTheKillSwitch(t *testing.T) {
	for _, value := range []string{"1", "true", "yes"} {
		t.Run(value, func(t *testing.T) {
			r, selected, _ := verifiedCachedRelease(t)
			t.Setenv("SPARKWING_ENGINE_FULL_VERIFY", value)
			flipLastByte(t, selected.Executable)
			_, err := r.Ensure(t.Context(), selected.Identity, selected.Target)
			requireCode(t, err, hosterr.IntegrityFailure)
		})
	}
}

func TestCachedEngineRehashesForAnotherTrustSet(t *testing.T) {
	r, selected, stamps := verifiedCachedRelease(t)
	config := r.config
	config.TrustedKeys = append(append(config.TrustedKeys[:0:0], config.TrustedKeys...), signingKeys(testSigningKey(t))...)
	other, err := NewResolver(config)
	if err != nil {
		t.Fatal(err)
	}
	other.stamp = stamps.stamper
	flipLastByte(t, selected.Executable)
	_, hit, err := other.cached(t.Context(), selected.Identity, selected.Target)
	if hit {
		t.Fatal("a check under another trust set reused this one's identity")
	}
	requireCode(t, err, hosterr.IntegrityFailure)
}

func TestCachedEngineFastPathWritesNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SPARKWING_HOME", home)
	r, selected, _ := verifiedCachedRelease(t)
	before := treeListing(t, home, r.config.CacheDirectory)
	for range 3 {
		if _, err := r.Ensure(t.Context(), selected.Identity, selected.Target); err != nil {
			t.Fatal(err)
		}
	}
	if after := treeListing(t, home, r.config.CacheDirectory); !bytes.Equal(before, after) {
		t.Fatalf("engine checks wrote state:\nbefore\n%s\nafter\n%s", before, after)
	}
}

func treeListing(t *testing.T, roots ...string) []byte {
	t.Helper()
	var listing bytes.Buffer
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			listing.WriteString(path + " " + info.Mode().String() + " " + info.ModTime().String())
			if !entry.IsDir() {
				listing.WriteString(" " + digest(mustRead(t, path)))
			}
			listing.WriteByte('\n')
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return listing.Bytes()
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func retainedReplacement(t *testing.T) (*Resolver, engineid.Identity, string, *fakeStamps) {
	t.Helper()
	t.Setenv("SPARKWING_ENGINE_FULL_VERIFY", "")
	target := nativeEngine
	version := "v0.69.2-dev+retained"
	// hack: a trailer keeps the edited last byte out of the section headers the build-info check parses.
	body := append(fixtureExecutable(t, version, target), []byte("retained executable trailer")...)
	identity := engineid.Identity{Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v0.0.0", Replacement: "../sdk"}, Version: version, ManifestDigest: digest(body)}
	dir := t.TempDir()
	resolver, err := NewResolver(Config{CacheDirectory: t.TempDir(), LocalBuildDirectory: dir})
	if err != nil {
		t.Fatal(err)
	}
	path := resolver.retainedPath(identity, target)
	if err := os.WriteFile(path, body, 0o700); err != nil {
		t.Fatal(err)
	}
	stamps := newFakeStamps()
	resolver.stamp = stamps.stamper
	resolver.installed = func() (string, error) {
		t.Error("a valid accepted retained engine must be used without reading the installed CLI")
		return "", os.ErrNotExist
	}
	if _, err := resolver.Ensure(t.Context(), identity, target); err != nil {
		t.Fatal(err)
	}
	return resolver, identity, path, stamps
}

func TestRetainedEngineSkipsRehashWhileItsIdentityHolds(t *testing.T) {
	resolver, identity, path, _ := retainedReplacement(t)
	flipLastByte(t, path)
	selected, err := resolver.Ensure(t.Context(), identity, nativeEngine)
	if err != nil {
		t.Fatalf("an unchanged identity must skip the rehash, so the edited bytes go unread: %v", err)
	}
	if selected.Executable != path || selected.Identity != identity {
		t.Fatalf("retained selection = %+v", selected)
	}
}

func TestRetainedEngineRehashesWhenItsIdentityOrPinMoves(t *testing.T) {
	cases := map[string]func(*fakeStamps, *engineid.Identity){
		"rewritten in place": func(s *fakeStamps, _ *engineid.Identity) {
			s.set(func(stamp *fileStamp, _ *bool) { stamp.modified++; stamp.changed++ })
		},
		"modification time restored": func(s *fakeStamps, _ *engineid.Identity) {
			s.set(func(stamp *fileStamp, _ *bool) { stamp.changed++ })
		},
		"identity unavailable": func(s *fakeStamps, _ *engineid.Identity) {
			s.set(func(_ *fileStamp, settled *bool) { *settled = false })
		},
		"another pin": func(_ *fakeStamps, identity *engineid.Identity) { identity.Pin.Replacement = "../other-sdk" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			resolver, identity, path, stamps := retainedReplacement(t)
			resolver.installed = func() (string, error) { return "", os.ErrNotExist }
			change(stamps, &identity)
			flipLastByte(t, path)
			_, err := resolver.Ensure(t.Context(), identity, nativeEngine)
			requireCode(t, err, hosterr.IntegrityFailure)
		})
	}
	t.Run("kill switch", func(t *testing.T) {
		resolver, identity, path, _ := retainedReplacement(t)
		resolver.installed = func() (string, error) { return "", os.ErrNotExist }
		t.Setenv("SPARKWING_ENGINE_FULL_VERIFY", "1")
		flipLastByte(t, path)
		_, err := resolver.Ensure(t.Context(), identity, nativeEngine)
		requireCode(t, err, hosterr.IntegrityFailure)
	})
}

func TestFullVerifyHostRehashesEveryAttempt(t *testing.T) {
	for _, setting := range []string{"", "1", "invalid"} {
		t.Run("setting="+setting, func(t *testing.T) {
			r, selected, _ := verifiedCachedRelease(t)
			r.config.FullVerify = true
			t.Setenv("SPARKWING_ENGINE_FULL_VERIFY", setting)
			flipLastByte(t, selected.Executable)
			_, err := r.Ensure(t.Context(), selected.Identity, selected.Target)
			requireCode(t, err, hosterr.IntegrityFailure)
		})
	}
	t.Run("retained", func(t *testing.T) {
		resolver, identity, path, _ := retainedReplacement(t)
		resolver.installed = func() (string, error) { return "", os.ErrNotExist }
		resolver.config.FullVerify = true
		flipLastByte(t, path)
		_, err := resolver.Ensure(t.Context(), identity, nativeEngine)
		requireCode(t, err, hosterr.IntegrityFailure)
	})
}

func TestFullVerifyHostSkipsRehashOnlyWhenExplicitlyOptedOut(t *testing.T) {
	for _, setting := range []string{"0", "false"} {
		t.Run(setting, func(t *testing.T) {
			r, selected, _ := verifiedCachedRelease(t)
			r.config.FullVerify = true
			t.Setenv("SPARKWING_ENGINE_FULL_VERIFY", setting)
			flipLastByte(t, selected.Executable)
			if _, err := r.Ensure(t.Context(), selected.Identity, selected.Target); err != nil {
				t.Fatalf("an explicit opt-out must allow the shortcut on a full-verify host: %v", err)
			}
		})
	}
}

// hack: a descriptor already read to its end is the check after the hash, where a racing write shows up.
func movesDuringHash(file *os.File) (fileStamp, bool) {
	stamp := fileStamp{device: 1, inode: 2, size: 3, modified: 4, changed: 5}
	if offset, err := file.Seek(0, io.SeekCurrent); err != nil || offset > 0 {
		stamp.changed++
	}
	return stamp, true
}

func TestIdentityThatMovesDuringTheHashIsNotRemembered(t *testing.T) {
	t.Setenv("SPARKWING_ENGINE_FULL_VERIFY", "")
	body := append(fixtureExecutable(t, "v0.69.2-dev+retained", nativeEngine), []byte("retained executable trailer")...)
	identity := engineid.Identity{Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v0.0.0", Replacement: "../sdk"}, Version: "v0.69.2-dev+retained", ManifestDigest: digest(body)}
	resolver, err := NewResolver(Config{CacheDirectory: t.TempDir(), LocalBuildDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	path := resolver.retainedPath(identity, nativeEngine)
	if err := os.WriteFile(path, body, 0o700); err != nil {
		t.Fatal(err)
	}
	resolver.stamp = movesDuringHash
	resolver.installed = func() (string, error) { return "", os.ErrNotExist }
	if _, err := resolver.Ensure(t.Context(), identity, nativeEngine); err != nil {
		t.Fatal(err)
	}
	flipLastByte(t, path)
	_, err = resolver.Ensure(t.Context(), identity, nativeEngine)
	requireCode(t, err, hosterr.IntegrityFailure)
}
