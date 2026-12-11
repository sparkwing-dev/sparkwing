package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const daemonProfileDefaultSeconds = 30

type daemonProfileResult struct {
	Type    string `json:"type"`
	Seconds int    `json:"seconds,omitempty"`
	Bytes   int    `json:"bytes"`
	SavedTo string `json:"saved_to"`
}

type profileCapture func(ctx context.Context, kind string, seconds int) ([]byte, error)

func runDaemonProfile(inv clisurface.Invocation) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runDaemonProfileCommand(ctx, inv, os.Stdout, os.Stderr, runtime.GOOS, func(ctx context.Context, kind string, seconds int) ([]byte, error) {
		return wingdclient.ProfileLocalController(ctx, "", kind, seconds)
	})
}

func runDaemonProfileCommand(ctx context.Context, inv clisurface.Invocation, out, diagnostics io.Writer, goos string, capture profileCapture) error {
	format := inv.Output(color.IsInteractiveStdout())
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), out, format)
	}
	if goos != "linux" && goos != "darwin" {
		return &apierr.Error{Code: apierr.BadRequest, Message: "controller profiles are supported on Linux and macOS"}
	}
	kind, dest := inv.Value("type"), inv.Value("dest")
	result := daemonProfileResult{Type: kind, SavedTo: dest}
	timed := wingd.DaemonProfileTimed(kind)
	switch {
	case !timed && inv.Has("seconds"):
		return &clisurface.UsageError{Path: inv.Command.Path, Message: fmt.Sprintf("--seconds applies only to cpu, mutex and block profiles; a %s profile is a snapshot", kind)}
	case timed && inv.Has("seconds"):
		seconds, err := strconv.Atoi(inv.Value("seconds"))
		if err != nil || seconds < 1 || seconds > wingd.DaemonProfileMaxSeconds {
			return &clisurface.UsageError{Path: inv.Command.Path, Message: fmt.Sprintf("--seconds must be a whole number from 1 to %d", wingd.DaemonProfileMaxSeconds)}
		}
		result.Seconds = seconds
	case timed:
		result.Seconds = daemonProfileDefaultSeconds
	}
	if err := destinationAvailable(inv.Command.Path, dest); err != nil {
		return err
	}
	if result.Seconds > 0 {
		if _, err := fmt.Fprintf(diagnostics, "Capturing a %d-second %s profile of the local controller.\n", result.Seconds, kind); err != nil {
			return err
		}
	}
	data, err := capture(ctx, kind, result.Seconds)
	if errors.Is(err, wingdclient.ErrNoDaemon) {
		return &apierr.Error{Code: hosterr.Unavailable, Message: "no local controller is running for this Sparkwing home", Hint: "start one with " + followUpCommand("dashboard open") + ", then profile it"}
	}
	if err := errors.Join(err, ctx.Err()); err != nil {
		return err
	}
	if err := writeNewPrivateFile(dest, data); err != nil {
		return err
	}
	result.Bytes = len(data)
	switch format {
	case "json":
		return json.NewEncoder(out).Encode(result)
	case "plain":
		_, err = fmt.Fprintln(out, dest)
		return err
	}
	shown := opsview.DisplayText(dest)
	if _, err = fmt.Fprintf(out, "Saved the %s profile (%s) to %s\n", kind, opsview.HumanBytes(int64(len(data))), shown); err != nil || shown != dest {
		// safety: a path that needs terminal escaping has no faithful shell word, so it gets no runnable hint.
		return err
	}
	_, err = fmt.Fprintf(out, "Read it: go tool pprof -top %s\n", shellWord(dest))
	return err
}

// safety: refuse any existing path, including a symlink, and leave no partial file behind.
func writeNewPrivateFile(path string, data []byte) (err error) {
	file, err := fssecure.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}
