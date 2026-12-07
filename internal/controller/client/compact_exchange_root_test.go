package client

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestCompactStartupRequiresStoredRoot(t *testing.T) {
	for _, got := range []heldRead{
		{compactRoot: "accepted-root"},
		{acceptedOmitted: "identity"},
		{acceptedOmitted: "identity", compactRoot: "other-root"},
	} {
		client := LocalHostClient{run: "run", accepted: &heldAccepted{compactRoot: "accepted-root"}}
		snapshot := runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{ID: "run"}}}
		err := client.acceptNodeSnapshot(&snapshot, &got)
		if err == nil || !strings.Contains(err.Error(), "stored root") {
			t.Fatalf("startup root check accepted %v: %v", got, err)
		}
	}
}
