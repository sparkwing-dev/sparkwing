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
		editErr, wantErr  error
		fileLimit         uint64
	}{
		{name: "longer", after: old + "go 1.26.0\n", want: old + "go 1.26.0\n"},
		{name: "same length", after: strings.ToUpper(old), want: strings.ToUpper(old)},
		{name: "shorter", after: "module m\n", want: "module m\n"},
		{name: "the edit fails", after: "module m\n", editErr: refused, wantErr: refused, want: old},
		// safety: a file size limit inside the new tail stands in for a disk that fills during the write.
		{name: "the disk fills", after: strings.ToUpper(old) + "go 1.26.0\n", fileLimit: uint64(len(old)) + 4, wantErr: syscall.EFBIG, want: old},
		// safety: a limit inside the old content lets the write replace part of it before it fails.
		{name: "the write stops partway", after: "MODULE M\n", fileLimit: 4, wantErr: syscall.EFBIG, want: old},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "go.mod")
			if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.fileLimit > 0 {
				limitFileSize(t, tc.fileLimit)
			}

			err := EditUnderFileLock(path, func(before []byte) ([]byte, error) {
				if string(before) != old {
					t.Errorf("edit received %q, want %q", before, old)
				}
				return []byte(tc.after), tc.editErr
			})

			if !errors.Is(err, tc.wantErr) {
				t.Errorf("EditUnderFileLock = %v, want %v", err, tc.wantErr)
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != tc.want {
				t.Errorf("content = %q, %v; want %q", body, err, tc.want)
			}
		})
	}
}

func limitFileSize(t *testing.T, limit uint64) {
	t.Helper()
	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		t.Fatal(err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: limit, Max: original.Max}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
			t.Error(err)
		}
		signal.Reset(syscall.SIGXFSZ)
	})
}
