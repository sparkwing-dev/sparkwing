package controller

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func TestFailureFilterIgnoresWhatAJobWaitsFor(t *testing.T) {
	for _, test := range []struct {
		name string
		node runstate.NodeRow
		want bool
	}{
		{"pending", runstate.NodeRow{Status: runstate.StatusPending}, false},
		{"approval", runstate.NodeRow{Status: runstate.StatusApprovalPending}, false},
		{"paused after start", runstate.NodeRow{Status: runstate.StatusRunning, WaitingSince: new(time.Now())}, false},
		{"running", runstate.NodeRow{Status: runstate.StatusRunning}, true},
		{"done", runstate.NodeRow{Status: runstate.StatusDone}, true},
	} {
		test.node.StatusDetail = "needs 2 cores"
		view := store.RunView{Snapshot: store.RunSnapshot{Run: store.RunRow{Execution: runstate.Execution{Number: 1}}, Nodes: []runstate.NodeRow{test.node}}}
		if got := runSelectionMatches(view, controllerwire.RunQuery{Error: "needs 2 cores"}); got != test.want {
			t.Errorf("%s: matched=%t, want %t", test.name, got, test.want)
		}
	}
}
