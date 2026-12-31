package main

import (
	"context"
	"io"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

type updateLocalUnits struct {
	wingd.ManagedUnitManager
	services dashboardServices
}

func (u updateLocalUnits) Refresh(ctx context.Context, opts wingd.LocalStartOptions) error {
	if err := u.ManagedUnitManager.Refresh(ctx, opts); err != nil {
		return err
	}
	installed, err := u.ManagedUnitManager.ControllerInstalled(ctx)
	if err != nil || installed {
		return err
	}
	status, err := u.services.lifecycle.Status(ctx)
	if err != nil || !status.Running || status.Version == opts.Version {
		return err
	}
	u.services.options.Executable, u.services.options.Version = opts.Executable, opts.Version
	return runDaemonLifecycleCommand(ctx, clisurface.Invocation{Command: clisurface.Command{Path: "sparkwing daemon restart"}}, io.Discard,
		func(context.Context) (dashboardServices, error) { return u.services, nil })
}
