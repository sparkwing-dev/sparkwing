package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func runWingdActivate(inv clisurface.Invocation) error {
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, inv.Output(false))
	}
	home, restore := inv.Value("home"), inv.Value("restore")
	if !filepath.IsAbs(home) || !filepath.IsAbs(restore) {
		return &clisurface.UsageError{Path: inv.Command.Path, Message: "--home and --restore must be absolute paths"}
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return wingd.ActivateManagedBuilds(home, executable, restore)
}

func runWingdRun(inv clisurface.Invocation) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runWingdRunCommand(ctx, inv, os.Stdout, wingd.LocalStartOptions{Version: installedVersion()}, func(ctx context.Context, options wingd.LocalStartOptions) (wingd.LocalRuntime, error) {
		services, err := resolveLocalServicesAt(ctx, options.Home)
		return services.runtime, err
	})
}

func runWingdRunCommand(ctx context.Context, inv clisurface.Invocation, out io.Writer, options wingd.LocalStartOptions, resolve func(context.Context, wingd.LocalStartOptions) (wingd.LocalRuntime, error)) error {
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), out, inv.Output(false))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	options, err := foregroundOptions(inv, options)
	if err != nil {
		return err
	}
	runtime, err := resolve(ctx, options)
	if err != nil {
		return err
	}
	if runtime == nil {
		return &apierr.Error{Code: hosterr.Unavailable, Message: "foreground local controller runtime is unavailable"}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return runtime.Run(ctx, options)
}

func foregroundOptions(inv clisurface.Invocation, options wingd.LocalStartOptions) (wingd.LocalStartOptions, error) {
	for _, name := range []string{"home", "version", "standalone-reason"} {
		if inv.Has(name) && strings.TrimSpace(inv.Value(name)) == "" {
			return options, &clisurface.UsageError{Path: inv.Command.Path, Message: "--" + name + " requires a nonempty value"}
		}
	}
	for _, name := range []string{"budget", "headroom", "state-db"} {
		if inv.Has(name) {
			return options, &apierr.Error{Code: hosterr.Unavailable, Message: "foreground runtime cannot receive --" + name, Hint: "the local runtime contract requires this option before it can be used"}
		}
	}
	if inv.Has("home") {
		options.Home = inv.Value("home")
	}
	if options.Home == "" {
		defaults, err := paths.DefaultPaths()
		if err != nil {
			return options, err
		}
		options.Home = defaults.Root
	}
	home, err := filepath.Abs(options.Home)
	if err != nil {
		return options, err
	}
	options.Home = home
	if options.Executable == "" {
		options.Executable, err = os.Executable()
		if err != nil {
			return options, err
		}
	}
	if inv.Has("version") && inv.Value("version") != options.Version {
		return options, &clisurface.UsageError{Path: inv.Command.Path, Message: fmt.Sprintf("--version %q does not match the executing build %q", inv.Value("version"), options.Version)}
	}
	options.Standalone = options.Standalone || inv.Has("standalone-reason")
	return options, nil
}
