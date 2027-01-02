package main

import (
	"context"
	"os"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/runners"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// safety: retain owner stop causes so cleanup can distinguish unrelated failures.
type localRunnerLifecycle interface {
	Register(context.Context, localhostwire.LocalRunnerInstance) (localhostwire.LocalRunnerInstance, error)
	Activate(context.Context, string) error
	Drain(context.Context, string) error
	Watch(context.Context, string, runstate.LocalRunnerState) (localhostwire.LocalRunnerInstance, error)
	Stop(context.Context, string) error
}

func localRunnerInstance(id, prefix, version string) (localhostwire.LocalRunnerInstance, error) {
	instance := localhostwire.LocalRunnerInstance{ID: id, CapabilityPrefix: prefix, PID: os.Getpid(), Version: version}
	birth, err := procgroup.ProcessBirth(instance.PID)
	if err != nil {
		return instance, err
	}
	instance.ProcessBirth = birth
	// hack: the schema requires a value and nothing reads it.
	instance.BuildIdentity = "unknown"
	return instance, nil
}

func watchLocalRunner(ctx context.Context, lifecycle localRunnerLifecycle, id string, loop *runners.Loop) error {
	for {
		instance, err := lifecycle.Watch(ctx, id, runstate.LocalRunnerActive)
		if err != nil {
			loop.Drain()
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if instance.State != runstate.LocalRunnerActive {
			loop.Drain()
			return nil
		}
	}
}
