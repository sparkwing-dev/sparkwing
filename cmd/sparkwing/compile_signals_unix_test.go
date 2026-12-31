//go:build !windows

package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"testing"
)

func TestInterruptContextLeavesIgnoredSignalsIgnored(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ignored syscall.Signal
	}{
		{"interrupt", syscall.SIGINT},
		{"hangup", syscall.SIGHUP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command, line := startSignalChild(t, tc.ignored)
			if line != "survived\n" {
				t.Fatalf("child wrote %q, want it to survive the signal it was started to ignore", line)
			}
			if err := command.Wait(); err != nil {
				t.Fatalf("child that ignored the signal = %v, want success", err)
			}
		})
	}
}

func TestRaiseEndsTheProcessBeforeItReturns(t *testing.T) {
	if os.Getenv(signalChild) != "" {
		runSignalChild(t)
	}
	for range 20 {
		command, line := startSignalChild(t, 0)
		if line != "armed\n" {
			t.Fatalf("child wrote %q", line)
		}
		// safety: only a termination signal is armed whatever this test was started to ignore.
		if err := command.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		err := command.Wait()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
			t.Fatalf("terminated process = %v, want it ended by the signal", err)
		}
	}
}

const signalChild = "SPARKWING_TEST_RAISE"

func startSignalChild(t *testing.T, ignored syscall.Signal) (*exec.Cmd, string) {
	t.Helper()
	setup := ""
	if ignored != 0 {
		setup = fmt.Sprintf("trap '' %d; ", ignored)
	}
	command := exec.CommandContext(t.Context(), "/bin/sh", "-c", setup+`exec "$0" "$@"`,
		os.Args[0], "-test.run=^TestRaiseEndsTheProcessBeforeItReturns$")
	command.Env = append(os.Environ(), fmt.Sprintf("%s=%d", signalChild, ignored))
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil {
		t.Fatalf("child wrote %q: %v", line, err)
	}
	return command, line
}

func runSignalChild(t *testing.T) {
	number, err := strconv.Atoi(os.Getenv(signalChild))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop, raise := interruptContext()
	defer stop()
	if ignored := syscall.Signal(number); ignored != 0 && signal.Ignored(ignored) {
		if err := errors.Join(syscall.Kill(os.Getpid(), ignored), ctx.Err()); err != nil {
			t.Fatal(err)
		}
		fmt.Println("survived")
		os.Exit(0)
	}
	fmt.Println("armed")
	<-ctx.Done()
	raise()
	os.Exit(1)
}
