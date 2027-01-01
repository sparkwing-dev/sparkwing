package source

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"
)

func SetLookupHost(t *testing.T, lookup sourceurl.Lookup) {
	previous := lookupHost
	lookupHost = lookup
	t.Cleanup(func() { lookupHost = previous })
}
