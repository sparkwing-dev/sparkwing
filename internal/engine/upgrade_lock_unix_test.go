//go:build !windows

package engine

import (
	"bytes"
	"context"
	"errors"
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
	cases := []struct{ name, locked, edited string }{
		{"another sparkwing command holds the project", ".", "go.mod"},
		{"go holds go.mod", ".sparkwing/go.mod", "go.mod"},
		{"go holds go.sum after go.mod is written", ".sparkwing/go.sum", "go.sum"},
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
			want := make(map[string]string)
			for _, name := range []string{"go.mod", "go.sum"} {
				body, err := os.ReadFile(filepath.Join(sparkwingDir, name))
				if err != nil {
					t.Fatal(err)
				}
				want[name] = string(body)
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
			// safety: other waits pass in an instant, so only the write of the held file, or the project itself, counts.
			waiting := func() bool {
				body, err := os.ReadFile(filepath.Join(sparkwingDir, "go.mod"))
				if err != nil {
					t.Fatal(err)
				}
				goModWritten := string(body) != want["go.mod"]
				trace := stacks[:runtime.Stack(stacks, true)]
				return goModWritten == (tc.edited == "go.sum") && bytes.Contains(trace, []byte("userconfig.flockWait(")) &&
					(tc.locked == "." || bytes.Contains(trace, []byte("engine.writePin(")))
			}
			for !waiting() {
				select {
				case got := <-done:
					t.Fatalf("upgrade finished without waiting: applied=%v, %v", got.result.Applied, got.err)
				default:
					runtime.Gosched()
				}
			}
			if project, err := os.Open(repo); err != nil {
				t.Fatal(err)
			} else {
				if err := syscall.Flock(int(project.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
					t.Errorf("locking the project while upgrade waits to write = %v, want it held", err)
				}
				_ = project.Close()
			}
			want[tc.edited] += "// edited beside the upgrade\n"
			if err := os.WriteFile(filepath.Join(sparkwingDir, tc.edited), []byte(want[tc.edited]), 0o600); err != nil {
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
			for name, want := range want {
				if body, err := os.ReadFile(filepath.Join(sparkwingDir, name)); err != nil || string(body) != want {
					t.Errorf("%s = %q, %v; want %q", name, body, err, want)
				}
			}
		})
	}
}
