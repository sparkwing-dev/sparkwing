package nodehost

import "github.com/sparkwing-dev/sparkwing/pkg/projectconfig"

// safety: Entrypoint is the SDK registration key, which may differ from the invoked name.
type pipelineIdentity struct {
	Entrypoint string
}

func resolvePipeline(config *projectconfig.Config, invoked string) pipelineIdentity {
	selection := pipelineIdentity{Entrypoint: invoked}
	if config != nil {
		for _, pipeline := range config.Pipelines {
			if pipeline.Name == invoked {
				selection.Entrypoint = pipeline.Entrypoint
				break
			}
		}
	}
	return selection
}
