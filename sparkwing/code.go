package sparkwing

import (
	"context"

	sdkserve "github.com/sparkwing-dev/sparkwing/sparkwing/runtime"
)

// CodeName returns the code name the engine reports for this run. It works in a
// job or step body and in the SkipIf, BeforeRun, Verify, AfterRun, Memo and
// Generate callbacks. It fails elsewhere, and with the reason when the run has
// no name.
func CodeName(ctx context.Context) (string, error) {
	return sdkserve.CodeName(ctx)
}
