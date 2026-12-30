package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runners"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
)

func localNativeHostingConfig(home string, options client.EngineOptions, admission *nodehost.LocalAdmission, requesterSecrets map[string]string) runners.NativeHostingConfig {
	return runners.NativeHostingConfig{
		Home: home, Controller: options, Admission: admission, SubmitAccept: procenv.SubmitAcceptAll(), RequesterSecrets: requesterSecrets,
		LocalController: usesLocalControllerSocket(options),
		Source: func(_ context.Context, unit controllerwire.ClaimedUnit, connection client.EngineOptions) (source.Options, error) {
			return localAwardSourceOptions(home, unit, connection)
		},
	}
}

func localRunnerHosting(home string, options client.EngineOptions) runners.Hosting {
	hosting := runners.NativeHosting(localNativeHostingConfig(home, options, nodehost.MachineAdmission(home, installedVersion()), nil))
	bind := hosting.Bind
	hosting.Bind = func(ctx context.Context, unit controllerwire.ClaimedUnit, controller controllerwire.Controller) (nodehost.NativeServices, capability.Principal, error) {
		services, principal, err := bind(ctx, unit, controller)
		if err != nil {
			return services, principal, err
		}
		err = bindLocalProfiles(ctx, home, options, unit, &services)
		return services, principal, err
	}
	return hosting
}

// safety: nobody can interrupt a background publication and it holds its runner; one stalled upload may use the whole limit.
const backgroundPublicationLimit = limits.DataUploadURLTTL

func bindLocalProfiles(ctx context.Context, home string, options client.EngineOptions, unit controllerwire.ClaimedUnit, services *nodehost.NativeServices) error {
	request := unit.Request.Request
	if request.Origin != runspec.OriginLocal {
		return nil
	}
	if profile := request.Options.CacheFrom.Value; profile != "" {
		snapshots, err := nodehost.NewFileEnvironmentSnapshots(filepath.Join(home, "environments"))
		if err != nil {
			return err
		}
		environment, err := snapshots.Load(ctx, request.Env)
		if err != nil {
			return err
		}
		cache, closeCache, err := openProfileCache(ctx, environment, profile, request.Git, request.Source.Location.LocalCheckout)
		if err != nil {
			return err
		}
		services.Storage.RemoteCache = cache
		closeHost := services.Close
		services.Close = func() error { return errors.Join(closeHost(), closeCache()) }
	}
	if unit.Unit == capability.UnitTrigger && request.Options.Publish.Value != "" {
		closeHost := services.Close
		services.Close = func() error {
			err := closeHost()
			finished, cancel := context.WithTimeout(context.WithoutCancel(ctx), backgroundPublicationLimit)
			defer cancel()
			options.Bearer = nil
			if publishErr := publishLocalProfile(finished, home, options, request.Options.Publish.Value, unit.RunID); publishErr != nil {
				slog.Warn("local run completed but publication failed", "run_id", unit.RunID, "err", publishErr)
			}
			return err
		}
	}
	return nil
}
