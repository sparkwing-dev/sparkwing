package repos

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// describeRepo builds the pipeline binary a repository declares, or installs
// its TypeScript pipeline's dependencies, and returns gated discovery.
func describeRepo(ctx context.Context, absPath string) (*runspec.DeclarationGate, error) {
	sparkwingDir := filepath.Join(absPath, ".sparkwing")
	if _, err := os.Stat(sparkwingDir); err != nil {
		return nil, fmt.Errorf("no .sparkwing/ at %s: %w", sparkwingDir, err)
	}
	ts, err := pipelineentry.IsTypeScript(sparkwingDir)
	if err != nil {
		return nil, err
	}
	if ts {
		entry, err := pipelineentry.Prepare(ctx, sparkwingDir, os.Environ(), os.Stderr)
		if err != nil {
			return nil, err
		}
		return describePipelines(ctx, entry, absPath)
	}
	entry, remove, err := CompileForDescribe(ctx, sparkwingDir, os.Stderr)
	if err != nil {
		return nil, err
	}
	defer remove()
	return describePipelines(ctx, entry, absPath)
}

func PipelineNamesForRepo(ctx context.Context, absPath string) ([]string, error) {
	schemas, err := describeRepo(ctx, absPath)
	if err != nil {
		return nil, err
	}
	return pipelineNames(schemas.Presentation().Pipelines), nil
}

func describePipelines(ctx context.Context, entry pipelineentry.Command, workDir string) (*runspec.DeclarationGate, error) {
	doc, err := Describe(ctx, entry, workDir)
	if err != nil {
		return nil, fmt.Errorf("describe %s: %w", entry[len(entry)-1], err)
	}
	return doc, nil
}

func pipelineNames(schemas []runspec.PipelinePresentation) []string {
	names := make([]string, 0, len(schemas))
	for _, s := range schemas {
		if s.Name != "" {
			names = append(names, s.Name)
		}
	}
	return names
}
