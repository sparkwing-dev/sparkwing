package source

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/gotoolchain"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// Acquire installs the acquired checkout with its verified selected engine.
func Acquire(ctx context.Context, spec Spec, options Options) (entry *Entry, err error) {
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	if options.Engines == nil {
		return nil, errors.New("source acquisition requires an engine resolver")
	}
	if options.Target.Binary != releaseasset.Sparkwing {
		return nil, errors.New("source acquisition requires the SDK-matched sparkwing engine")
	}
	if _, err := options.Target.Name(); err != nil {
		return nil, err
	}
	if options.Prepared != nil {
		started := time.Now()
		restored, err := options.Prepared.restore(ctx, spec, options)
		cache := &engine.SDKCache{Outcome: "miss"}
		if restored != nil {
			cache.Outcome = "hit"
			cache.BytesFetched = &restored.cacheBytesFetched
		}
		options.recordTiming(ctx, "restore", started, err == nil, restored != nil, cache)
		if restored != nil || err != nil {
			return restored, err
		}
	}
	started := time.Now()
	entry, err = PrepareCheckout(ctx, spec, options)
	options.RecordTiming(ctx, "checkout", started, err == nil, false)
	if err != nil {
		return nil, errors.Join(err, context.Cause(ctx))
	}
	defer func() {
		if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
			err = errors.Join(err, cause)
		}
		if err != nil {
			err = errors.Join(err, entry.Close())
			entry = nil
		}
	}()
	if options.SDK == "" {
		options.SDK = engineid.GoSDK
		typescript, err := pipelineentry.IsTypeScript(entry.Directory)
		if err != nil {
			return entry, err
		}
		if typescript {
			options.SDK = engineid.TypeScriptSDK
		}
	}
	started = time.Now()
	entry.Engine, err = resolveEngine(ctx, spec, options, entry.Directory)
	options.RecordTiming(ctx, "engine", started, err == nil, false)
	if err != nil {
		return entry, err
	}
	if err := context.Cause(ctx); err != nil {
		return entry, err
	}
	environment, err := sourceEnvironment(options, procenv.Install)
	if err != nil {
		return entry, err
	}
	install := options.InstallSDK
	if install == nil {
		install = func(ctx context.Context, selected engine.Resolved, request engine.SDKInstallRequest) (engine.SDKCommand, error) {
			return selected.InstallSDK(ctx, request)
		}
	}
	relative, err := filepath.Rel(entry.pipelineCheckout, entry.Directory)
	if err != nil {
		return entry, err
	}
	started = time.Now()
	command, err := install(gotoolchain.WithSession(ctx, environment, nil), entry.Engine, engine.SDKInstallRequest{
		Directory: entry.pipelineCheckout, PipelineDir: relative, SDK: options.SDK, Environment: environment, Masker: options.Base.Masker,
		NoBincache: spec.NoBincache, HashAllFiles: spec.HashAllFiles,
	})
	if err != nil {
		options.recordTiming(ctx, "sdk_install", started, false, false, command.Cache)
		var refusal *apierr.Error
		if errors.As(err, &refusal) && refusal.Code == apierr.PlanFailed {
			return entry, err
		}
		return entry, fmt.Errorf("install source entry: %w", err)
	}
	entry.releaseSDK = command.Close
	err = context.Cause(ctx)
	if err == nil && (command.Directory != entry.Directory || len(command.Command) == 0 || command.Command[0] == "") {
		err = errors.New("source installer returned no SDK command")
	}
	if err == nil {
		for _, arg := range command.Command {
			if strings.ContainsRune(arg, '\x00') {
				err = errors.New("source installer returned an invalid SDK command")
				break
			}
		}
	}
	options.recordTiming(ctx, "sdk_install", started, err == nil, false, command.Cache)
	if err != nil {
		return entry, err
	}
	entry.Command = append([]string{}, command.Command...)
	if options.Prepared != nil && options.Prepared.Publish {
		started = time.Now()
		publishErr := options.Prepared.publish(ctx, spec, options, entry)
		options.RecordTiming(ctx, "publish", started, publishErr == nil, false)
		if publishErr != nil {
			return entry, fmt.Errorf("publish prepared pipeline: %w", publishErr)
		}
	}
	return entry, nil
}

// RecordTiming emits a stage boundary through process logs and the host's run-log adapter.
func (o Options) RecordTiming(ctx context.Context, stage string, started time.Time, success, reused bool) {
	o.recordTiming(ctx, stage, started, success, reused, nil)
}

func (o Options) recordTiming(ctx context.Context, stage string, started time.Time, success, reused bool, cache *engine.SDKCache) {
	if cache != nil && !cache.Valid() {
		cache = nil
	}
	receipt := Timing{Cache: cache, Stage: stage, StartedAt: started.UTC(), DurationMS: max(0, time.Since(started).Milliseconds()), Success: success, Reused: reused}
	logger := slog.Default()
	if o.DiagnosticRunID != "" {
		logger = logger.With("run_id", o.DiagnosticRunID)
	}
	logger.InfoContext(ctx, "source preparation", "stage", stage, "duration_ms", receipt.DurationMS, "success", success, "reused", reused)
	if o.Timing != nil {
		o.Timing(ctx, receipt)
	}
}

func resolveEngine(ctx context.Context, spec Spec, options Options, directory string) (engine.Resolved, error) {
	if err := context.Cause(ctx); err != nil {
		return engine.Resolved{}, err
	}
	readPin := options.ReadPin
	if readPin == nil {
		readPin = engine.ReadPin
	}
	pin, err := readPin(directory, options.SDK)
	if err != nil {
		return engine.Resolved{}, fmt.Errorf("read source SDK pin: %w", err)
	}
	if err := context.Cause(ctx); err != nil {
		return engine.Resolved{}, err
	}
	var resolved engine.Resolved
	if spec.Engine == nil {
		resolved, err = options.Engines.Resolve(ctx, pin, options.Target)
	} else {
		if spec.Engine.Pin != pin {
			return engine.Resolved{}, errors.New("source SDK pin differs from the sealed engine")
		}
		resolved, err = options.Engines.Ensure(ctx, *spec.Engine, options.Target)
	}
	if err != nil {
		return engine.Resolved{}, fmt.Errorf("resolve source engine: %w", err)
	}
	if resolved.Identity.Pin != pin || resolved.Target != options.Target || !filepath.IsAbs(resolved.Executable) || resolved.Identity.ManifestDigest == "" {
		return engine.Resolved{}, errors.New("source engine resolution returned an incomplete or mismatched identity")
	}
	if spec.Engine != nil && resolved.Identity != *spec.Engine {
		return engine.Resolved{}, errors.New("source engine resolution differs from the sealed engine")
	}
	return resolved, nil
}

func sourceEnvironment(options Options, kind procenv.Kind) ([]string, error) {
	build := options.BuildEnvironment
	if build == nil {
		build = procenv.Build
	}
	env, err := build(kind, options.Base, procenv.Runtime{})
	if err != nil {
		return nil, fmt.Errorf("source process environment: %w", err)
	}
	return slices.Collect(env.Values()), nil
}
