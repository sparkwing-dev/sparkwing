package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
)

func daemonProfileInvocation(t *testing.T, args ...string) clisurface.Invocation {
	t.Helper()
	inv, err := clisurface.Parse("sparkwing", append([]string{"daemon", "profile"}, args...))
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

type profileCaptureCall struct {
	kind    string
	seconds int
}

func recordingCapture(calls *[]profileCaptureCall, data []byte, err error) profileCapture {
	return func(_ context.Context, kind string, seconds int) ([]byte, error) {
		*calls = append(*calls, profileCaptureCall{kind, seconds})
		return data, err
	}
}

func TestDaemonProfileSavesAnOwnerOnlyFile(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "controller.cpu.pprof")
	var out, diagnostics bytes.Buffer
	var calls []profileCaptureCall
	inv := daemonProfileInvocation(t, "--type", "cpu", "--seconds", "20", "--dest", dest, "-o", "json")
	if err := runDaemonProfileCommand(t.Context(), inv, &out, &diagnostics, "linux", recordingCapture(&calls, []byte("profile"), nil)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("profile mode %v, want 0600", info.Mode().Perm())
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "profile" {
		t.Fatalf("profile contents %q (%v)", data, err)
	}
	var result daemonProfileResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result != (daemonProfileResult{Type: "cpu", Seconds: 20, Bytes: 7, SavedTo: dest}) || !slices.Equal(calls, []profileCaptureCall{{"cpu", 20}}) {
		t.Fatalf("result %+v calls %+v", result, calls)
	}
	if !strings.Contains(diagnostics.String(), "20-second cpu profile") {
		t.Fatalf("timed capture announced nothing on stderr: %q", diagnostics.String())
	}
}

func TestDaemonProfileRefusesAnExistingDestinationBeforeCapturing(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.pprof")
	if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.pprof")
	if err := os.Symlink(filepath.Join(dir, "absent"), link); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{existing, link} {
		var calls []profileCaptureCall
		inv := daemonProfileInvocation(t, "--type", "heap", "--dest", dest)
		err := runDaemonProfileCommand(t.Context(), inv, &bytes.Buffer{}, &bytes.Buffer{}, "linux", recordingCapture(&calls, []byte("profile"), nil))
		if !errors.Is(err, os.ErrExist) || exitCodeFor(err) != 2 || len(calls) != 0 {
			t.Fatalf("%s: error=%v exit=%d calls=%d", dest, err, exitCodeFor(err), len(calls))
		}
	}
	if data, _ := os.ReadFile(existing); string(data) != "keep" {
		t.Fatalf("existing file overwritten: %q", data)
	}
	if _, err := os.Lstat(filepath.Join(dir, "absent")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink target was created: %v", err)
	}
}

func TestDaemonProfileNeverReplacesAFileCreatedDuringCapture(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "raced.pprof")
	capture := func(context.Context, string, int) ([]byte, error) {
		return []byte("profile"), os.WriteFile(dest, []byte("other"), 0o644)
	}
	err := runDaemonProfileCommand(t.Context(), daemonProfileInvocation(t, "--type", "heap", "--dest", dest), &bytes.Buffer{}, &bytes.Buffer{}, "linux", capture)
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("error=%v", err)
	}
	if data, _ := os.ReadFile(dest); string(data) != "other" {
		t.Fatalf("raced file replaced: %q", data)
	}
}

func TestDaemonProfileSecondsFollowTheProfileType(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		seconds int
		usage   bool
	}{
		{args: []string{"--type", "cpu"}, seconds: 30},
		{args: []string{"--type", "mutex", "--seconds", "5"}, seconds: 5},
		{args: []string{"--type", "block", "--seconds", "60"}, seconds: 60},
		{args: []string{"--type", "heap"}},
		{args: []string{"--type", "goroutine", "--seconds", "5"}, usage: true},
		{args: []string{"--type", "cpu", "--seconds", "61"}, usage: true},
		{args: []string{"--type", "mutex", "--seconds", "9223372036854775807"}, usage: true},
		{args: []string{"--type", "allocs", "--seconds", "5"}, usage: true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var calls []profileCaptureCall
			var diagnostics bytes.Buffer
			dest := filepath.Join(t.TempDir(), "out.pprof")
			err := runDaemonProfileCommand(t.Context(), daemonProfileInvocation(t, append(tc.args, "--dest", dest)...), &bytes.Buffer{}, &diagnostics, "linux", recordingCapture(&calls, []byte("p"), nil))
			if tc.usage {
				if err == nil || exitCodeFor(err) != 2 || len(calls) != 0 || diagnostics.Len() != 0 {
					t.Fatalf("error=%v calls=%v progress=%q", err, calls, diagnostics.String())
				}
				return
			}
			if err != nil || len(calls) != 1 || calls[0].seconds != tc.seconds {
				t.Fatalf("error=%v calls=%v", err, calls)
			}
		})
	}
}

func TestDaemonProfileRejectsUnservedTypesBeforeCapturing(t *testing.T) {
	for _, kind := range []string{"cmdline", "trace", "threadcreate", "symbol", "goroutine2"} {
		if _, err := clisurface.Parse("sparkwing", []string{"daemon", "profile", "--type", kind, "--dest", filepath.Join(t.TempDir(), "out")}); err == nil || exitCodeFor(err) != 2 {
			t.Fatalf("--type %s: %v", kind, err)
		}
	}
}

func TestDaemonProfileTypesMatchTheController(t *testing.T) {
	inv := daemonProfileInvocation(t, "--type", "cpu", "--dest", "x")
	for _, flag := range inv.Command.Flags {
		if flag.Name == "type" {
			if !slices.Equal(flag.Values, wingd.DaemonProfileTypes()) {
				t.Fatalf("CLI types %v, controller types %v", flag.Values, wingd.DaemonProfileTypes())
			}
			return
		}
	}
	t.Fatal("sparkwing daemon profile has no --type flag")
}

func TestDaemonProfileExplainsAnAbsentController(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.pprof")
	var calls []profileCaptureCall
	err := runDaemonProfileCommand(t.Context(), daemonProfileInvocation(t, "--type", "heap", "--dest", dest), &bytes.Buffer{}, &bytes.Buffer{}, "linux", recordingCapture(&calls, nil, wingdclient.ErrNoDaemon))
	if err == nil || !strings.Contains(err.Error(), "no local controller is running") {
		t.Fatalf("error=%v", err)
	}
	if _, statErr := os.Lstat(dest); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("failed capture left a file: %v", statErr)
	}
}

func TestDaemonProfileRefusesWindowsBeforeCapturing(t *testing.T) {
	var calls []profileCaptureCall
	dest := filepath.Join(t.TempDir(), "out.pprof")
	err := runDaemonProfileCommand(t.Context(), daemonProfileInvocation(t, "--type", "heap", "--dest", dest), &bytes.Buffer{}, &bytes.Buffer{}, "windows", recordingCapture(&calls, []byte("p"), nil))
	if err == nil || !strings.Contains(err.Error(), "Linux and macOS") || len(calls) != 0 {
		t.Fatalf("error=%v calls=%v", err, calls)
	}
	if _, statErr := os.Lstat(dest); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("refused capture left a file: %v", statErr)
	}
}

func TestDaemonProfileCancelledAfterCaptureWritesNoFile(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.pprof")
	ctx, cancel := context.WithCancel(t.Context())
	capture := func(context.Context, string, int) ([]byte, error) {
		cancel()
		return []byte("profile"), nil
	}
	if err := runDaemonProfileCommand(ctx, daemonProfileInvocation(t, "--type", "heap", "--dest", dest), &bytes.Buffer{}, &bytes.Buffer{}, "linux", capture); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
	if _, statErr := os.Lstat(dest); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("cancelled command wrote a file: %v", statErr)
	}
}

func TestDaemonProfileQuotesTheDestinationInItsReadHint(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "it's here.pprof")
	var out bytes.Buffer
	var calls []profileCaptureCall
	if err := runDaemonProfileCommand(t.Context(), daemonProfileInvocation(t, "--type", "goroutine", "--dest", dest, "-o", "pretty"), &out, &bytes.Buffer{}, "linux", recordingCapture(&calls, []byte("p"), nil)); err != nil {
		t.Fatal(err)
	}
	want := "go tool pprof -top '" + strings.ReplaceAll(dest, "'", `'\''`) + "'"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("read hint %q lacks %q", out.String(), want)
	}
}

func TestDaemonProfileOmitsTheReadHintForAPathNeedingTerminalEscapes(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "a\rb.pprof")
	var out bytes.Buffer
	var calls []profileCaptureCall
	if err := runDaemonProfileCommand(t.Context(), daemonProfileInvocation(t, "--type", "heap", "--dest", dest, "-o", "pretty"), &out, &bytes.Buffer{}, "linux", recordingCapture(&calls, []byte("p"), nil)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "go tool pprof") || strings.ContainsRune(out.String(), '\r') {
		t.Fatalf("unsafe read hint: %q", out.String())
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatal(err)
	}
}
