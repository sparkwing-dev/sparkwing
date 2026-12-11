package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"runtime"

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

// safety: true marks commands that may start the local controller because they run or change work. Every
// registered command has an entry; any other command reaches the controller through connectorFor and never starts it,
// because a controller started by a read lingers in whatever home the caller resolved.
var startsLocalController = map[string]bool{
	"sparkwing":                                     false,
	"sparkwing __complete":                          false,
	"sparkwing __runner-account-pause":              false,
	"sparkwing __runner-account-read":               false,
	"sparkwing __runner-account-write":              false,
	"sparkwing __sdk-install":                       false,
	"sparkwing __tick":                              true,
	"sparkwing account":                             false,
	"sparkwing account delete":                      false,
	"sparkwing billing":                             false,
	"sparkwing billing balance":                     false,
	"sparkwing billing refill":                      true,
	"sparkwing billing request-tier":                true,
	"sparkwing billing standing":                    false,
	"sparkwing cache":                               false,
	"sparkwing cache explain":                       false,
	"sparkwing cache prune":                         false,
	"sparkwing cache status":                        false,
	"sparkwing cache warm":                          false,
	"sparkwing commands":                            false,
	"sparkwing completion":                          false,
	"sparkwing daemon":                              false,
	"sparkwing daemon events":                       false,
	"sparkwing daemon install":                      true,
	"sparkwing daemon profile":                      false,
	"sparkwing daemon restart":                      true,
	"sparkwing daemon start":                        true,
	"sparkwing daemon status":                       false,
	"sparkwing daemon stop":                         false,
	"sparkwing daemon uninstall":                    false,
	"sparkwing dashboard":                           false,
	"sparkwing dashboard logs":                      false,
	"sparkwing dashboard open":                      true,
	"sparkwing dashboard status":                    false,
	"sparkwing debug":                               false,
	"sparkwing debug attach":                        true,
	"sparkwing debug resume":                        true,
	"sparkwing debug show":                          false,
	"sparkwing docs":                                false,
	"sparkwing docs list":                           false,
	"sparkwing docs migrations":                     false,
	"sparkwing docs read":                           false,
	"sparkwing docs search":                         false,
	"sparkwing doctor":                              false,
	"sparkwing examples":                            false,
	"sparkwing info":                                false,
	"sparkwing login":                               false,
	"sparkwing operator":                            false,
	"sparkwing operator limits":                     false,
	"sparkwing operator limits set":                 true,
	"sparkwing operator limits show":                false,
	"sparkwing operator object-store":               false,
	"sparkwing operator object-store reset-breaker": true,
	"sparkwing operator object-store show-settings": false,
	"sparkwing operator object-store set-retention": true,
	"sparkwing operator object-store status":        false,
	"sparkwing operator secrets":                    false,
	"sparkwing operator secrets rotate":             true,
	"sparkwing operator teams":                      false,
	"sparkwing operator teams create":               true,
	"sparkwing operator teams reissue-admin":        true,
	"sparkwing operator teams show":                 false,
	"sparkwing operator tokens":                     false,
	"sparkwing operator tokens create":              true,
	"sparkwing operator tokens list":                false,
	"sparkwing operator tokens revoke":              true,
	"sparkwing operator tokens rotate":              true,
	"sparkwing operator warm-capacity":              false,
	"sparkwing operator warm-capacity set":          true,
	"sparkwing operator warm-capacity show":         false,
	"sparkwing overflow":                            false,
	"sparkwing overflow set":                        true,
	"sparkwing overflow show":                       false,
	"sparkwing pipeline":                            false,
	"sparkwing pipeline hooks":                      false,
	"sparkwing pipeline hooks install":              false,
	"sparkwing pipeline hooks status":               false,
	"sparkwing pipeline hooks uninstall":            false,
	"sparkwing pipeline lint":                       false,
	"sparkwing pipeline list":                       false,
	"sparkwing pipeline new":                        false,
	"sparkwing pipeline plan":                       false,
	"sparkwing pipeline show":                       false,
	"sparkwing pipeline sparks":                     false,
	"sparkwing pipeline sparks add":                 false,
	"sparkwing pipeline sparks catalog":             false,
	"sparkwing pipeline sparks delete":              false,
	"sparkwing pipeline sparks inflate":             false,
	"sparkwing pipeline sparks lint":                false,
	"sparkwing pipeline sparks list":                false,
	"sparkwing pipeline sparks update":              false,
	"sparkwing pipeline trigger":                    true,
	"sparkwing pipeline upgrade":                    false,
	"sparkwing pools":                               false,
	"sparkwing pools allow":                         true,
	"sparkwing pools disallow":                      true,
	"sparkwing pools list":                          false,
	"sparkwing profiles":                            false,
	"sparkwing profiles add":                        false,
	"sparkwing profiles delete":                     false,
	"sparkwing profiles list":                       false,
	"sparkwing profiles set":                        false,
	"sparkwing profiles show":                       false,
	"sparkwing queue":                               false,
	"sparkwing queue list":                          false,
	"sparkwing queue priority":                      true,
	"sparkwing repos":                               false,
	"sparkwing repos add":                           false,
	"sparkwing repos delete":                        false,
	"sparkwing repos list":                          false,
	"sparkwing repos prune":                         false,
	"sparkwing repos show":                          false,
	"sparkwing repos update":                        true,
	"sparkwing run":                                 true,
	"sparkwing runners":                             false,
	"sparkwing runners add":                         false,
	"sparkwing runners delete":                      false,
	"sparkwing runners install-service":             false,
	"sparkwing runners list":                        false,
	"sparkwing runners pause":                       false,
	"sparkwing runners resume":                      false,
	"sparkwing runners uninstall-service":           false,
	"sparkwing runs":                                false,
	"sparkwing runs annotations":                    false,
	"sparkwing runs annotations add":                true,
	"sparkwing runs annotations list":               false,
	"sparkwing runs approvals":                      false,
	"sparkwing runs approvals approve":              true,
	"sparkwing runs approvals deny":                 true,
	"sparkwing runs approvals list":                 false,
	"sparkwing runs artifacts":                      false,
	"sparkwing runs cancel":                         true,
	"sparkwing runs grep":                           false,
	"sparkwing runs list":                           false,
	"sparkwing runs logs":                           false,
	"sparkwing runs pin":                            true,
	"sparkwing runs prune":                          true,
	"sparkwing runs retry":                          true,
	"sparkwing runs stats":                          false,
	"sparkwing runs status":                         false,
	"sparkwing runs timing":                         false,
	"sparkwing runs unpin":                          true,
	"sparkwing schedules":                           false,
	"sparkwing schedules install":                   true,
	"sparkwing schedules list":                      false,
	"sparkwing schedules pause":                     true,
	"sparkwing schedules resume":                    true,
	"sparkwing schedules run":                       true,
	"sparkwing schedules set":                       true,
	"sparkwing schedules show":                      false,
	"sparkwing schedules uninstall":                 true,
	"sparkwing secrets":                             false,
	"sparkwing secrets delete":                      true,
	"sparkwing secrets list":                        false,
	"sparkwing secrets rotate":                      true,
	"sparkwing secrets set":                         true,
	"sparkwing secrets show":                        false,
	"sparkwing subscriptions":                       false,
	"sparkwing subscriptions create":                true,
	"sparkwing subscriptions delete":                true,
	"sparkwing subscriptions list":                  false,
	"sparkwing subscriptions rotate-secret":         true,
	"sparkwing subscriptions show":                  false,
	"sparkwing team":                                false,
	"sparkwing team delete":                         true,
	"sparkwing team settings":                       false,
	"sparkwing team settings set":                   true,
	"sparkwing team settings show":                  false,
	"sparkwing tokens":                              false,
	"sparkwing tokens create":                       true,
	"sparkwing tokens list":                         false,
	"sparkwing tokens revoke":                       true,
	"sparkwing tokens rotate":                       true,
	"sparkwing update":                              false,
	"sparkwing version":                             false,
	"sparkwing version hold":                        false,
	"sparkwing wingd":                               false,
	"sparkwing wingd activate":                      false,
	"sparkwing wingd run":                           true,
	"sparkwing wingd runner":                        false,
	"sparkwing-controller":                          false,
	"sparkwing-controller admin":                    false,
	"sparkwing-controller admin freeze":             false,
	"sparkwing-controller admin runner-labels":      false,
	"sparkwing-controller admin session":            false,
	"sparkwing-controller admin unfreeze":           false,
	"sparkwing-runner":                              false,
	"sparkwing-runner launch":                       false,
	"sparkwing-runner run-node":                     false,
	"sparkwing-runner start":                        false,
	"sparkwing-runner version":                      false,
	"sparkwing-runner warm":                         false,
}

func connectorFor(path string) controllerConnector {
	if startsLocalController[path] {
		return controllerOptions
	}
	return runningControllerOptions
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

func startLocalControllerHint() string {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		return "run " + followUpCommand("daemon start") + ", or " + followUpCommand("daemon install") + " to keep one running as a login service"
	}
	return "run " + followUpCommand("daemon start")
}

type noLocalControllerError struct{ refusal *apierr.Error }

func (e noLocalControllerError) Error() string { return e.refusal.Error() }

func (e noLocalControllerError) Unwrap() error { return e.refusal }

func noLocalController(home string) error {
	return noLocalControllerError{&apierr.Error{Code: hosterr.Unavailable, Message: "no local controller is running for " + describeLocalHome(home), Hint: startLocalControllerHint()}}
}

func describeLocalHome(home string) string {
	resolved, err := paths.DefaultPaths()
	if err != nil || filepath.Clean(resolved.Root) != filepath.Clean(home) {
		return "home " + home
	}
	if paths.HomeSource() == "SPARKWING_HOME" {
		return "home " + home + " (from SPARKWING_HOME)"
	}
	return "home " + home + " (default under HOME)"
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

func usesLocalControllerSocket(options client.EngineOptions) bool {
	if options.HTTP == nil {
		return false
	}
	socket, ok := options.HTTP.Transport.(*controllerSocketTransport)
	return ok && socket != nil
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
