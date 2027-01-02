package sparkwing

import (
	"context"

	sdkserve "github.com/sparkwing-dev/sparkwing/sparkwing/runtime"
)

// CodeName returns the code name the engine reports for this run. It fails with
// the reason when there is none, and outside a job or step body.
func CodeName(ctx context.Context) (string, error) {
	return sdkserve.CodeName(ctx)
}
