package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func runRunsPin(ctx context.Context, inv clisurface.Invocation, pinned bool) error {
	format := inv.Output(color.IsInteractiveStdout())
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, format)
	}
	ids, err := collectRunIDs(inv.Flags["run"], os.Stdin)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return &clisurface.UsageError{Path: inv.Command.Path, Message: "at least one run is required"}
	}
	options, closeTransport, err := controllerOptions(ctx, inv.Value("profile"))
	if err != nil {
		return err
	}
	defer closeTransport()
	c, err := client.NewRunPinner(options)
	if err != nil {
		return err
	}
	return pinRunIDs(ctx, c, ids, pinned, os.Stdout, format)
}

type pinRecord struct {
	controllerwire.RunPin
	Error *apierr.Error `json:"error,omitempty"`
}

func pinRunIDs(ctx context.Context, c controllerwire.RunPinner, ids []string, pinned bool, out io.Writer, format string) error {
	var failures []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		pin, err := c.PinRun(ctx, id, pinned)
		record := pinRecord{RunPin: pin}
		if err != nil {
			record.RunPin = controllerwire.RunPin{RunID: id}
			failures = append(failures, fmt.Errorf("run %s: %w", id, err))
			if !errors.As(err, &record.Error) {
				record.Error = &apierr.Error{Code: hosterr.Internal, Message: err.Error()}
			}
		}
		if err := writePinRecord(out, record, format); err != nil {
			return errors.Join(append(failures, err)...)
		}
	}
	return errors.Join(failures...)
}

func writePinRecord(out io.Writer, record pinRecord, format string) error {
	if format == "json" {
		return json.NewEncoder(out).Encode(record)
	}
	if record.Error != nil {
		return nil //nolint:nilerr // The record carries its error, which the caller reports after writing.
	}
	if format == "plain" {
		_, err := fmt.Fprintln(out, opsview.DisplayText(record.RunID))
		return err
	}
	state := "unpinned; retention may delete it"
	if record.Pinned {
		state = "pinned; retention keeps it until it is unpinned"
	}
	_, err := fmt.Fprintf(out, "%s: %s\n", opsview.DisplayText(record.RunID), state)
	return err
}
