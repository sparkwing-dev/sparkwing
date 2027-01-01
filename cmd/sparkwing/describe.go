package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/internal/repos"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func describedPipelines(ctx context.Context, sparkwingDir string) ([]runspec.PipelinePresentation, error) {
	ts, err := pipelineentry.IsTypeScript(sparkwingDir)
	if err != nil {
		return nil, err
	}
	var entry pipelineentry.Command
	if ts {
		entry, err = pipelineentry.TypeScript(sparkwingDir)
		if err != nil {
			return nil, err
		}
	} else {
		built, remove, err := repos.CompileForDescribe(ctx, sparkwingDir, io.Discard)
		if err != nil {
			return nil, err
		}
		defer remove()
		entry = built
	}
	doc, err := describeEntry(ctx, sparkwingDir, entry)
	if err != nil {
		return nil, err
	}
	return doc.Presentation().Pipelines, nil
}

func pipelineFlags(ctx context.Context, sparkwingDir, pipelineName string) ([]nodewire.ArgumentDescription, error) {
	identity, err := pipelineIdentityAt(sparkwingDir, pipelineName)
	if err != nil {
		return nil, err
	}
	schemas, err := describedPipelines(ctx, sparkwingDir)
	if err != nil {
		return nil, err
	}
	for _, schema := range schemas {
		if schema.Name == identity.Entrypoint {
			return schema.Args, nil
		}
	}
	return nil, fmt.Errorf("pipeline %q: presentation unavailable", identity.Name)
}

func describeEntry(ctx context.Context, sparkwingDir string, entry pipelineentry.Command) (*runspec.DeclarationGate, error) {
	doc, err := repos.Describe(ctx, entry, filepath.Dir(sparkwingDir))
	if err != nil {
		return doc, fmt.Errorf("describe %s: %w", entry[len(entry)-1], err)
	}
	return doc, nil
}
