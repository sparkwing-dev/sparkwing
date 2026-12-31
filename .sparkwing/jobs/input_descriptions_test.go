package jobs

import (
	"testing"

	sdkserve "github.com/sparkwing-dev/sparkwing/sparkwing/runtime"
)

func TestPipelineInputsCarryDescriptions(t *testing.T) {
	doc, err := sdkserve.DefaultOperations.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, pipeline := range doc.Pipelines {
		for _, arg := range pipeline.Args {
			if arg.Description == "" {
				t.Errorf("%s --%s has no description", pipeline.Name, arg.Name)
			}
		}
	}
}
