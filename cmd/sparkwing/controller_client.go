package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"

	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func resolveEngineController(ctx context.Context, profileName string) (controllerwire.Controller, func(), error) {
	options, closeTransport, err := controllerOptions(ctx, profileName)
	if err != nil {
		return nil, nil, err
	}
	c, err := client.NewEngineClient(options)
	if err != nil {
		closeTransport()
		return nil, nil, err
	}
	return c, closeTransport, nil
}

func resolveRunReader(ctx context.Context, profileName string, connect controllerConnector) (controllerwire.RunReader, func(), error) {
	options, closeTransport, err := connect(ctx, profileName)
	if err != nil {
		return nil, nil, err
	}
	c, err := client.NewRunReader(options)
	if err != nil {
		closeTransport()
		return nil, nil, err
	}
	return c, closeTransport, nil
}

type controllerConnector func(ctx context.Context, profileName string) (client.EngineOptions, func(), error)

// safety: these commands only read, so they never start a controller; one started here would linger in whatever
// home the caller resolved, and controllers in different homes do not share CPU admission.
var readOnlyCommands = map[string]bool{
	"sparkwing debug show":            true,
	"sparkwing operator tokens list":  true,
	"sparkwing pools list":            true,
	"sparkwing queue list":            true,
	"sparkwing repos list":            true,
	"sparkwing repos show":            true,
	"sparkwing runners list":          true,
	"sparkwing runs annotations list": true,
	"sparkwing runs approvals list":   true,
	"sparkwing runs artifacts":        true,
	"sparkwing runs grep":             true,
	"sparkwing runs list":             true,
	"sparkwing runs logs":             true,
	"sparkwing runs stats":            true,
	"sparkwing runs status":           true,
	"sparkwing runs timing":           true,
	"sparkwing schedules list":        true,
	"sparkwing schedules show":        true,
	"sparkwing secrets list":          true,
	"sparkwing secrets show":          true,
	"sparkwing subscriptions list":    true,
	"sparkwing subscriptions show":    true,
	"sparkwing tokens list":           true,
}

func connectorFor(path string) controllerConnector {
	if readOnlyCommands[path] {
		return runningControllerOptions
	}
	return controllerOptions
}

func runningControllerOptions(ctx context.Context, profileName string) (client.EngineOptions, func(), error) {
	if profileName != "" {
		return controllerOptions(ctx, profileName)
	}
	home, err := wingd.HomeDir("")
	if err != nil {
		return client.EngineOptions{}, nil, err
	}
	return localControllerOptions(ctx, home, wingdclient.AwaitLocalController, nil)
}

const startLocalControllerHint = "read-only commands do not start one; sparkwing run or sparkwing dashboard open starts it"

func noLocalController(home string) error {
	return &apierr.Error{Code: hosterr.Unavailable, Message: "no local controller is running for " + describeLocalHome(home), Hint: startLocalControllerHint}
}

func describeLocalHome(home string) string {
	if resolved, err := paths.DefaultPaths(); err == nil && paths.HomeSource() == "SPARKWING_HOME" && filepath.Clean(resolved.Root) == filepath.Clean(home) {
		return "home " + home + " (from SPARKWING_HOME)"
	}
	return "home " + home
}

func controllerOptions(ctx context.Context, profileName string) (client.EngineOptions, func(), error) {
	options := client.EngineOptions{}
	closeTransport := func() {}
	if profileName != "" {
		profile, err := resolveProfileFlag(profileName)
		if err != nil {
			return options, nil, err
		}
		options.URL = profile.ControllerURL()
		options.Bearer = func(context.Context) (string, error) { return profile.ControllerToken(), nil }
	} else {
		home, err := wingd.HomeDir("")
		if err != nil {
			return options, nil, err
		}
		return localControllerOptions(ctx, home, wingdclient.QueryLocalController, resolveLocalServices)
	}
	return options, closeTransport, nil
}

type controllerSocketTransport struct {
	*http.Transport
	socket string
}

func controllerSocketOptions(socket string) (client.EngineOptions, func(), error) {
	if !filepath.IsAbs(socket) {
		return client.EngineOptions{}, nil, &apierr.Error{Code: hosterr.Unavailable, Message: "local controller returned a non-absolute API socket"}
	}
	socket = filepath.Clean(socket)
	hc := wingdclient.NewAPIClient(socket)
	transport := &controllerSocketTransport{socket: socket, Transport: hc.Transport.(*http.Transport)}
	hc.Transport = transport
	return client.EngineOptions{URL: wingdclient.APIBaseURL, HTTP: hc}, transport.CloseIdleConnections, nil
}

func localControllerOptions(ctx context.Context, home string, query func(context.Context, string) (wingd.LocalStatus, error), resolve func(context.Context) (dashboardServices, error)) (client.EngineOptions, func(), error) {
	if err := ctx.Err(); err != nil {
		return client.EngineOptions{}, nil, err
	}
	if !filepath.IsAbs(home) {
		return client.EngineOptions{}, nil, &apierr.Error{Code: hosterr.Unavailable, Message: "local controller home must be absolute"}
	}
	status, err := query(ctx, home)
	if err != nil && !errors.Is(err, wingdclient.ErrNoDaemon) {
		return client.EngineOptions{}, nil, err
	}
	if err != nil || !status.Running {
		// safety: a nil resolve marks a read-only caller, which must not start a controller.
		if resolve == nil {
			return client.EngineOptions{}, nil, noLocalController(home)
		}
		status, err = ensureLocalController(ctx, home, resolve)
		if err != nil {
			return client.EngineOptions{}, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return client.EngineOptions{}, nil, err
	}
	if !status.Running || status.PID <= 0 || status.Version == "" {
		return client.EngineOptions{}, nil, &apierr.Error{Code: hosterr.Unavailable, Message: "local controller has not established API readiness"}
	}
	admission, err := wingd.EnsureSocketPath(home)
	socket := wingd.APISocketBeside(admission)
	if err != nil {
		return client.EngineOptions{}, nil, err
	}
	return controllerSocketOptions(socket)
}
