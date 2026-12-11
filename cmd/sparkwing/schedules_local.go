package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/crons"
	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
)

type localScheduleRegistration = controllerwire.LocalScheduleRegistration

type localScheduleServices struct {
	lifecycle      wingd.LocalLifecycle
	units          wingd.ManagedUnitManager
	options        wingd.LocalStartOptions
	register       func(context.Context, localScheduleRegistration) (controllerwire.ScheduleRepoWritten, error)
	pin            func(context.Context, string, bool) (controllerwire.ScheduleView, error)
	tick           func(context.Context, bool) (controllerwire.TickView, error)
	installTimer   func(context.Context, wingd.LocalStartOptions) error
	activateTimer  func(context.Context) error
	uninstallTimer func(context.Context) error
}

func resolveLocalScheduleServices(ctx context.Context, home string) (localScheduleServices, error) {
	if err := context.Cause(ctx); err != nil {
		return localScheduleServices{}, err
	}
	home, err := wingd.HomeDir(home)
	if err != nil {
		return localScheduleServices{}, err
	}
	host, err := localServiceHost(home)
	if err != nil {
		return localScheduleServices{}, err
	}
	config, err := resolveLocalRuntimeConfig(home)
	if err != nil {
		return localScheduleServices{}, err
	}
	services, err := composeLocalServices(ctx, config, host)
	if err != nil {
		return localScheduleServices{}, err
	}
	return localScheduleServices{
		lifecycle: services.lifecycle, units: services.units, options: services.options,
		register: func(ctx context.Context, input localScheduleRegistration) (controllerwire.ScheduleRepoWritten, error) {
			manager, closeTransport, err := localScheduleTransport(ctx, home)
			if err != nil {
				return controllerwire.ScheduleRepoWritten{}, err
			}
			defer closeTransport()
			return manager.RegisterLocalSchedules(ctx, input)
		},
		pin: func(ctx context.Context, id string, pin bool) (controllerwire.ScheduleView, error) {
			manager, closeTransport, err := localScheduleTransport(ctx, home)
			if err != nil {
				return controllerwire.ScheduleView{}, err
			}
			defer closeTransport()
			return manager.SetLocalSchedulePinned(ctx, id, pin)
		},
		tick: func(ctx context.Context, dryRun bool) (controllerwire.TickView, error) {
			manager, closeTransport, err := localScheduleTransport(ctx, home)
			if err != nil {
				return controllerwire.TickView{}, err
			}
			defer closeTransport()
			return manager.TickLocalSchedules(ctx, dryRun)
		},
		installTimer: func(ctx context.Context, options wingd.LocalStartOptions) error {
			if options.Home != host.SparkwingHome || options.Executable != host.Binary || options.Version != host.Version {
				return fmt.Errorf("schedule timer differs from the captured local controller")
			}
			_, err := crontimer.Install(ctx, host)
			return err
		},
		activateTimer: func(ctx context.Context) error {
			_, err := crontimer.Activate(ctx, host)
			return err
		},
		uninstallTimer: func(ctx context.Context) error {
			_, err := crontimer.Uninstall(ctx, host)
			return err
		},
	}, nil
}

func validateLocalSchedules(services localScheduleServices) error {
	if services.lifecycle == nil {
		return scheduleUnavailable("the local controller lifecycle")
	}
	if !filepath.IsAbs(services.options.Home) {
		return scheduleUnavailable("an absolute captured state home")
	}
	return nil
}

// safety: fresh marks a timer this call creates, so an install that then arms nothing removes it again.
func prepareScheduleTimer(ctx context.Context, services localScheduleServices, goos string, install bool) (_ func(context.Context) error, fresh bool, _ error) {
	if goos == "windows" {
		return func(context.Context) error { return nil }, false, nil
	}
	if services.units == nil {
		return nil, false, scheduleUnavailable("the managed-unit manager")
	}
	units, err := services.units.Inspect(ctx)
	if err != nil {
		return nil, false, timerRefusal(install, err)
	}
	installed := false
	for _, unit := range units {
		if unit.Kind == wingd.ManagedSchedule {
			if unit.Home != services.options.Home {
				return nil, false, timerRefusal(install, fmt.Errorf("the schedule timer at %s belongs to another state home (%s)", unit.Name, unit.Home))
			}
			installed = true
		}
	}
	if install && installed {
		if services.activateTimer == nil {
			return nil, false, scheduleUnavailable("native schedule timer activation")
		}
		return func(ctx context.Context) error {
			if err := services.units.Refresh(ctx, services.options.Executable, services.options.Version); err != nil {
				return err
			}
			return services.activateTimer(ctx)
		}, false, nil
	}
	if install {
		if services.installTimer == nil || services.uninstallTimer == nil {
			return nil, false, scheduleUnavailable("native schedule timer installation")
		}
		return func(ctx context.Context) error { return services.installTimer(ctx, services.options) }, true, nil
	}
	if installed {
		if services.uninstallTimer == nil {
			return nil, false, scheduleUnavailable("native schedule timer removal")
		}
		return services.uninstallTimer, false, nil
	}
	return func(context.Context) error { return nil }, false, nil
}

func timerRefusal(install bool, err error) error {
	if !install {
		return err
	}
	return fmt.Errorf("no schedule was armed because the schedule timer cannot be installed: %w; resolve that, then run `%s` again", err, followUpCommand("schedules install"))
}

func installLocalSchedules(ctx context.Context, inv clisurface.Invocation, opts scheduleOptions, out io.Writer, command scheduleCommand) (err error) {
	if err := validateServiceSecretsKeys(); err != nil {
		return err
	}
	services, err := command.local(ctx, "")
	if err != nil {
		return err
	}
	if err := validateLocalSchedules(services); err != nil {
		return err
	}
	if services.register == nil {
		return scheduleUnavailable("checkout, environment and pin registration")
	}
	roots, err := command.roots(inv.Bool("all-repos"), false)
	if err != nil {
		return err
	}
	var requests []localScheduleRegistration
	var skipped [][]string
	count := 0
	environment := slices.Clone(command.environment())
	for _, root := range roots {
		cfg, err := command.load(root)
		if err != nil {
			return err
		}
		declarations, other, err := selectScheduleDeclarations(cfg, inv.Flags["schedule"], "local")
		if err != nil {
			return err
		}
		requests = append(requests, localScheduleRegistration{
			Mode: scheduleWriteMode(inv), RepoPath: root, Project: cfg, Schedules: declarations,
			Environment: slices.Clone(environment), Follow: inv.Bool("unpinned") || inv.Bool("no-prove"), Prove: !inv.Bool("no-prove"),
		})
		skipped = append(skipped, other)
		count += len(declarations)
	}
	rollback := false
	if count > 0 && !inv.Bool("no-timer") {
		timer, fresh, err := prepareScheduleTimer(ctx, services, command.goos, true)
		if err != nil {
			return err
		}
		// safety: the timer goes in before anything is armed, so a timer that
		// cannot fire never leaves schedules that look armed.
		if err := timer(ctx); err != nil {
			return fmt.Errorf("the schedule timer could not be installed, so no schedule was armed: %w; fix that and run `%s` again", err, followUpCommand("schedules install"))
		}
		rollback = fresh
	}
	defer func() {
		if err != nil && rollback {
			err = errors.Join(err, services.uninstallTimer(ctx))
		}
	}()
	if _, err := ensureLocalController(ctx, services.options.Home, func(context.Context) (dashboardServices, error) {
		return dashboardServices{lifecycle: services.lifecycle, options: services.options}, nil
	}); err != nil {
		return err
	}
	for i, request := range requests {
		var result controllerwire.ScheduleRepoWritten
		if request.Mode != controllerwire.ScheduleUpsert || len(request.Schedules) > 0 {
			result, err = services.register(ctx, request)
			if err != nil {
				return err
			}
			rollback = false
		}
		if err := renderScheduleInstallation(out, scheduleInstallation{Repo: request.RepoPath, ScheduleRepoWritten: result, Skipped: skipped[i]}, opts.format); err != nil {
			return err
		}
	}
	return nil
}

func changeLocalSchedules(ctx context.Context, inv clisurface.Invocation, opts scheduleOptions, out io.Writer, command scheduleCommand) error {
	services, err := command.local(ctx, "")
	if err != nil {
		return err
	}
	if err := validateLocalSchedules(services); err != nil {
		return err
	}
	uninstall := strings.HasSuffix(inv.Command.Path, " uninstall")
	if !uninstall && services.pin == nil {
		return scheduleUnavailable("local pin proofs and pin transactions")
	}
	var timer func(context.Context) error
	var root string
	if uninstall {
		timer, _, err = prepareScheduleTimer(ctx, services, command.goos, false)
		if err != nil {
			return err
		}
		if !inv.Bool("all-repos") && len(inv.Flags["schedule"]) == 0 {
			roots, err := command.roots(false, true)
			if err != nil {
				return err
			}
			root = roots[0]
		}
	}
	if _, err := ensureLocalController(ctx, services.options.Home, func(context.Context) (dashboardServices, error) {
		return dashboardServices{lifecycle: services.lifecycle, options: services.options}, nil
	}); err != nil {
		return err
	}
	connection, err := command.connect(ctx, "")
	if err != nil {
		return err
	}
	defer connection.close()
	rows, err := selectSchedules(ctx, inv, opts, connection.manager)
	if err != nil {
		return err
	}
	if uninstall {
		all, err := connection.manager.ListSchedules(ctx, controllerwire.ScheduleQuery{All: true})
		if err != nil {
			return err
		}
		if len(inv.Flags["schedule"]) == 0 {
			for _, row := range all.Schedules {
				if row.Where == "local" && (inv.Bool("all-repos") || filepath.Clean(row.RepoPath) == root) {
					rows = append(rows, controllerwire.DetailView{Schedule: row})
				}
			}
		}
	}
	for _, row := range rows {
		var result any
		if uninstall {
			result, err = connection.manager.DeleteSchedule(ctx, row.Schedule.ID)
		} else {
			result, err = services.pin(ctx, row.Schedule.ID, opts.action == "pin")
		}
		if err != nil {
			return err
		}
		if err := renderScheduleRecord(out, result, row.Schedule.ID, opts.format); err != nil {
			return err
		}
	}
	if uninstall {
		remaining, err := connection.manager.ListSchedules(ctx, controllerwire.ScheduleQuery{All: true})
		if err != nil {
			return err
		}
		if len(remaining.Schedules) == 0 {
			return timer(ctx)
		}
	}
	return nil
}

func runScheduleTick(inv clisurface.Invocation) error {
	return runScheduleTickCommand(context.Background(), inv, os.Stdout, resolveLocalScheduleServices)
}

func runScheduleTickCommand(ctx context.Context, inv clisurface.Invocation, out io.Writer, resolve func(context.Context, string) (localScheduleServices, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	format := inv.Output(color.IsInteractiveStdout())
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), out, format)
	}
	if inv.Has("home") && !filepath.IsAbs(inv.Value("home")) {
		return &clisurface.UsageError{Path: inv.Command.Path, Message: "--home requires an absolute state home"}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	services, err := resolve(ctx, inv.Value("home"))
	if err != nil {
		return err
	}
	if err := validateLocalSchedules(services); err != nil {
		return err
	}
	if inv.Has("home") && filepath.Clean(inv.Value("home")) != filepath.Clean(services.options.Home) {
		return scheduleUnavailable("the state home captured by the timer")
	}
	if services.tick == nil {
		return scheduleUnavailable("the controller-owned tick operation")
	}
	if _, err := ensureLocalController(ctx, services.options.Home, func(context.Context) (dashboardServices, error) {
		return dashboardServices{lifecycle: services.lifecycle, options: services.options}, nil
	}); err != nil {
		return err
	}
	result, err := services.tick(ctx, inv.Bool("dry-run"))
	if err != nil {
		return err
	}
	if format == "json" {
		err = json.NewEncoder(out).Encode(result)
	} else {
		_, err = fmt.Fprintln(out, result.At)
	}
	if err == nil && result.Error != "" {
		err = fmt.Errorf("schedule tick: %s", result.Error)
	}
	return err
}

func localScheduleTransport(ctx context.Context, home string) (controllerwire.LocalScheduleManager, func(), error) {
	options, closeTransport, err := localControllerOptions(ctx, home, wingdclient.QueryLocalController, func(ctx context.Context) (dashboardServices, error) { return resolveLocalServicesAt(ctx, home) })
	if err != nil {
		return nil, nil, err
	}
	manager, err := client.NewLocalScheduleManager(options)
	if err != nil {
		closeTransport()
		return nil, nil, err
	}
	return manager, closeTransport, nil
}

func proveLocalSchedule(ctx context.Context, home, root, pipeline string, environment []string) (_ crons.Proof, err error) {
	options, err := hostSourceOptions(home, environment, secrets.NewMasker(), true)
	if err != nil {
		return crons.Proof{}, err
	}
	selected, err := selectLocalRunSource(ctx, home, filepath.Join(root, ".sparkwing"), pipeline, runFlags{}, environment, options.Base.Masker)
	if err != nil {
		return crons.Proof{}, err
	}
	defer func() { err = errors.Join(err, selected.execution.Close()) }()
	spec, err := source.ForRequest(runspec.SealedRequest{Request: runspec.Request{Git: selected.git, Source: selected.source}})
	if err != nil {
		return crons.Proof{}, err
	}
	spec, err = localScheduleProofSource(ctx, spec, selected.execution.Directory, pipeline, options)
	if err != nil {
		return crons.Proof{}, err
	}
	options.SDK = ""
	entry, err := source.Acquire(ctx, spec, options)
	if err != nil {
		if entry != nil {
			err = errors.Join(err, entry.Close())
		}
		return crons.Proof{}, err
	}
	if entry == nil {
		return crons.Proof{}, errors.New("schedule source acquisition returned no entry")
	}
	if err := writeEngineNotices(os.Stderr, entry.Engine.Notices); err != nil {
		return crons.Proof{}, errors.Join(err, entry.Close())
	}
	if len(entry.Command) != 1 {
		environment, err := procenv.Build(procenv.Install, options.Base, procenv.Runtime{})
		if err != nil {
			return crons.Proof{}, errors.Join(err, entry.Close())
		}
		versionCommand := procenv.CommandContext(ctx, environment, entry.Command[0], "--version")
		versionCommand.Dir = entry.Directory
		version, err := versionCommand.Output()
		if err != nil {
			return crons.Proof{}, errors.Join(fmt.Errorf("identify Node runtime: %w", err), entry.Close())
		}
		identity, err := pipelineentry.Command(entry.Command).Identity(entry.Directory, string(version))
		if err != nil {
			return crons.Proof{}, errors.Join(err, entry.Close())
		}
		return crons.Proof{Identity: identity, Release: entry.Close}, nil
	}
	return crons.Proof{Binary: entry.Command[0], Release: entry.Close}, nil
}

func localScheduleProofSource(ctx context.Context, spec source.Spec, directory, pipeline string, options source.Options) (source.Spec, error) {
	typescript, err := pipelineentry.IsTypeScript(directory)
	if err != nil {
		return source.Spec{}, err
	}
	// safety: scheduled intake acquires committed code, so its proof must use the same source.
	if typescript {
		git, code, _, err := source.Select(ctx, spec, pipeline, runspec.Git{SHA: spec.SHA}, runspec.Source{Location: runspec.SourceLocation{PipelineDir: spec.PipelineDir}}, "", options)
		if err != nil {
			return source.Spec{}, err
		}
		spec.SHA, spec.PipelineSHA = git.SHA, code.Ref
	}
	return spec, nil
}
