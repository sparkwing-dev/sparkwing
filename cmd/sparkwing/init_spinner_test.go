//go:build darwin || linux

package main

import (
	"os"
	"testing"

	"golang.org/x/term"

	"github.com/sparkwing-dev/sparkwing/pkg/color"
)

func TestSpinnerPrintsOnePlainLineToARedirectedStderr(t *testing.T) {
	terminal := openTestTerminal(t)
	if !term.IsTerminal(int(terminal.Fd())) {
		t.Fatal("the test terminal is not a terminal")
	}
	stdout := os.Stdout
	t.Cleanup(func() { os.Stdout = stdout })
	os.Stdout = terminal
	got := captureStderr(t, func() { startSpinner("resolving")() })
	if want := color.Dim("==> resolving ...") + "\n"; got != want {
		t.Fatalf("redirected stderr = %q, want %q", got, want)
	}
}
