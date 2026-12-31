//go:build !windows

package procgroup

import (
	"os"
	"path/filepath"
	"testing"
)

func listFromPS(t *testing.T, rows string) ([]Info, error) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\nprintf '%s' '"+rows+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return psProcessTable(true)
}

func TestPSListingMarksAProcessWhoseSessionIsGoneAsExiting(t *testing.T) {
	const absent = "999999999"
	processes, err := listFromPS(t, " "+absent+"  81 S\n "+absent+"  81 Z\n")
	if err != nil || len(processes) != 1 || !processes[0].Exiting || processes[0].Session != 0 {
		t.Fatalf("listing = %+v, %v; want the live row exiting and the finished row left out", processes, err)
	}
}

func TestPSListingFailsOnALineItCannotRead(t *testing.T) {
	for _, rows := range []string{"1 1 S\nPID PGID STAT\n", "1 1\n", ""} {
		if processes, err := listFromPS(t, rows); err == nil {
			t.Errorf("rows %q listed %+v, want an error", rows, processes)
		}
	}
}
