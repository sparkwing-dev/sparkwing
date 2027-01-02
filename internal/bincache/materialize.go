package bincache

import (
	"context"
	"errors"
	"fmt"
)

// MaterializePipeline fetches the dependencies of the pipeline module in dir and
// compiles it to dest.
func MaterializePipeline(ctx context.Context, dir, dest string, options CompileOptions) error {
	if options.Environment == nil || options.Diagnostics == nil {
		return errors.New("pipeline materialization requires a captured environment and diagnostic writer")
	}
	if err := preparePipelineDependencies(ctx, dir, options); err != nil {
		return fmt.Errorf("prepare pipeline dependencies: %w", err)
	}
	return CompilePipeline(ctx, dir, dest, options)
}

func preparePipelineDependencies(ctx context.Context, dir string, options CompileOptions) error {
	args := []string{"list", "-deps", "-f", "{{if .Error}}{{.Error}}{{end}}"}
	preparation := options
	work, present := goWorkInScope(dir, options.Environment)
	if !present || !goWorkCovers(work, dir) {
		args = append(args, "-mod=mod")
		if present {
			preparation.Environment = withGoworkOff(options.Environment)
		}
		if overlay := EffectiveOverlay(dir, options.Environment); overlay != "" {
			args = append(args, "-modfile="+overlay)
		}
	}
	args = append(args, ".")
	return runGo(ctx, dir, args, preparation)
}
