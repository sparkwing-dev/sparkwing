//go:build !windows

package userconfig

import (
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestEditUnderFileLockWritesTheEditOrKeepsTheOldContent(t *testing.T) {
	refused := errors.New("refused")
	const old = "module consumer.example\n"
	cases := []struct {
		name, after, want string
		editErr           error
	}{
		{name: "longer", after: old + "go 1.26.0\n", want: old + "go 1.26.0\n"},
		{name: "same length", after: strings.ToUpper(old), want: strings.ToUpper(old)},
		{name: "shorter", after: "module m\n", want: "module m\n"},
		{name: "the edit fails", after: "module m\n", editErr: refused, want: old},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "go.mod")
			if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}

			err := EditUnderFileLock(path, func(before []byte) ([]byte, error) {
				if string(before) != old {
					t.Errorf("edit received %q, want %q", before, old)
				}
				return []byte(tc.after), tc.editErr
			})

			if !errors.Is(err, tc.editErr) {
				t.Errorf("EditUnderFileLock = %v, want %v", err, tc.editErr)
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != tc.want {
				t.Errorf("content = %q, %v; want %q", body, err, tc.want)
			}
		})
	}
}

func TestOverwriteKeepsTheOldContentWhenAWriteFails(t *testing.T) {
	const old = "module consumer.example\n"
	cases := []struct {
		name, after string
		fileLimit   uint64
	}{
		{name: "the disk fills in the new tail", after: strings.ToUpper(old) + "go 1.26.0\n", fileLimit: uint64(len(old)) + 4},
		{name: "the write stops inside the old content", after: "MODULE M\n", fileLimit: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "go.mod")
			if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()

			err = withFileSizeLimit(t, tc.fileLimit, func() error { return overwrite(f, []byte(old), []byte(tc.after)) })

			if !errors.Is(err, syscall.EFBIG) {
				t.Errorf("overwrite = %v, want %v", err, syscall.EFBIG)
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != old {
				t.Errorf("content = %q, %v; want %q", body, err, old)
			}
		})
	}
}

// safety: the limit covers the whole process, and go test logs every file a test opens to a file of its own,
// so write must not open one.
func withFileSizeLimit(t *testing.T, limit uint64, write func() error) error {
	t.Helper()
	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		t.Fatal(err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: limit, Max: original.Max}); err != nil {
		t.Fatal(err)
	}
	err := write()
	if restoreErr := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	return err
}
