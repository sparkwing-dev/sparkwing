package gotoolchain

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

var projectHoldLimit = 10 * time.Minute // safety: a cold download of the SDK's modules takes a few minutes on a slow link.

// Run owns cmd through cancellation, preserving failures from outside its termination.
func Run(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// safety: one owner must control cancellation; exec.CommandContext must not race its signal attribution.
	cmd.Cancel = nil
	return runToolchain(ctx, cmd)
}

// RunHoldingProject is Run for a command started while the project is locked. It
// stops the command and its children after ten minutes, so a download that never
// ends cannot keep every other sparkwing command waiting.
func RunHoldingProject(ctx context.Context, cmd *exec.Cmd) error {
	limited, cancel := context.WithTimeout(ctx, projectHoldLimit)
	defer cancel()
	err := Run(limited, cmd)
	if err != nil && ctx.Err() == nil && errors.Is(limited.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("stopped after %s so other sparkwing commands can edit the project; to finish, run `%s` in %s: %w",
			projectHoldLimit, strings.Join(cmd.Args, " "), cmd.Dir, limited.Err())
	}
	return err
}
