package repos

import (
	"context"
	"fmt"

	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

// PipelineNamesForRepo lists the pipelines the project file declares and does not mark hidden.
func PipelineNamesForRepo(_ context.Context, absPath string) ([]string, error) {
	_, cfg, err := projectconfig.Discover(absPath)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("no sparkwing project at %s", absPath)
	}
	var names []string
	for _, p := range cfg.Registry().Pipelines {
		if !p.Hidden {
			names = append(names, p.Name)
		}
	}
	return names, nil
}
