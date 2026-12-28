//go:build !windows

package main

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestRaiseEndsTheProcessBeforeItReturns(t *testing.T) {
	const child = "SPARKWING_TEST_RAISE"
	if os.Getenv(child) != "" {
		ctx, stop, raise := interruptContext()
		defer stop()
		if _, err := os.Stdout.WriteString("armed\n"); err != nil {
			t.Fatal(err)
		}
		<-ctx.Done()
		raise()
		os.Exit(1)
	}
	for range 20 {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRaiseEndsTheProcessBeforeItReturns$")
		command.Env = append(os.Environ(), child+"=1")
		output, err := command.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != "armed\n" {
			t.Fatalf("child wrote %q: %v", line, err)
		}
		if err := command.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		err = command.Wait()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
			t.Fatalf("interrupted process = %v, want it ended by the interrupt", err)
		}
	}
}
