//go:build !windows

package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestUpgradeKeepsAnEditMadeWhileItWaitsToApply(t *testing.T) {
	cases := []struct{ name, locked string }{
		{"another sparkwing command holds the project", "."},
		{"go holds go.mod", ".sparkwing/go.mod"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, transport, key, _, _ := fixtureResolver(t)
			target := releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
			transport.release(t, "v0.20.0", target, signedBundle(t, key, "v0.20.0", target, fixtureExecutable(t, "v0.20.0", target)))
			r.command = func(_ context.Context, stage, _ string, _ ...string) error {
				writeFixture(t, stage, "go.sum", []byte("updated checksums"))
				return nil
			}
			repo := t.TempDir()
			createUpgradeRepo(t, repo, engineid.GoSDK)
			sparkwingDir := filepath.Join(repo, ".sparkwing")
			original, err := os.ReadFile(filepath.Join(sparkwingDir, "go.mod"))
			if err != nil {
				t.Fatal(err)
			}
			holder, err := os.Open(filepath.Join(repo, tc.locked))
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close()
			if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}

			type outcome struct {
				result UpgradeResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := r.Upgrade(t.Context(), UpgradeRequest{Checkout: repo, SDK: engineid.GoSDK},
					verifyFunc(func(context.Context, string, Resolved) error { return nil }))
				done <- outcome{result, err}
			}()
			stacks := make([]byte, 1<<20)
			for !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("userconfig.flockWait(")) {
				select {
				case got := <-done:
					t.Fatalf("upgrade finished without waiting: applied=%v, %v", got.result.Applied, got.err)
				default:
					runtime.Gosched()
				}
			}
			edited := append(original, []byte("replace example.com/other => ./other\n")...)
			if err := os.WriteFile(filepath.Join(sparkwingDir, "go.mod"), edited, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
				t.Fatal(err)
			}

			got := <-done
			requireCode(t, got.err, apierr.Conflict)
			if got.result.Applied {
				t.Error("reported the refused upgrade as applied")
			}
			for name, want := range map[string]string{"go.mod": string(edited), "go.sum": "original native checksums\n"} {
				if body, err := os.ReadFile(filepath.Join(sparkwingDir, name)); err != nil || string(body) != want {
					t.Errorf("%s = %q, %v; want %q", name, body, err, want)
				}
			}
		})
	}
}
