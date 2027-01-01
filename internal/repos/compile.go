package repos

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/sparkwing-dev/sparkwing/internal/bincache"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
)

// CompileForDescribe builds the Go pipeline in sparkwingDir into a temporary
// directory that remove deletes.
func CompileForDescribe(ctx context.Context, sparkwingDir string, diagnostics io.Writer) (_ pipelineentry.Command, remove func(), err error) {
	dir, err := os.MkdirTemp("", "sparkwing-describe-")
	if err != nil {
		return nil, nil, err
	}
	remove = func() { _ = os.RemoveAll(dir) } //nolint:errcheck // a leftover temporary copy is harmless
	name := "pipeline"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	if err := bincache.CompilePipeline(ctx, sparkwingDir, path, bincache.CompileOptions{Environment: os.Environ(), Diagnostics: diagnostics}); err != nil {
		remove()
		return nil, nil, fmt.Errorf("compile %s: %w", sparkwingDir, err)
	}
	return pipelineentry.Binary(path), remove, nil
}
