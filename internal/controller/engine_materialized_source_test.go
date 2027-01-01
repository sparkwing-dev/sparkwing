package controller

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func FuzzEngineSnapshotPreservesGuardVerdict(f *testing.F) {
	f.Add("branch refused", false, false)
	f.Add("", false, true)
	f.Add("not a refusal", true, false)
	f.Fuzz(func(t *testing.T, reason string, passed, cancel bool) {
		snapshot := store.RunSnapshot{Run: store.RunRow{Execution: runstate.Execution{ID: "run", Plan: []byte(`{"jobs":[]}`), Spec: &runspec.Spec{Resolved: runspec.Resolved{Guards: runspec.Guards{When: []string{"where:local"}, Reason: reason, Passed: passed}}}}}}
		if cancel {
			now := time.Unix(1, 0)
			snapshot.Run.CancelRequestedAt = &now
		}
		graph, err := snapshot.Scheduling()
		if err != nil {
			t.Fatal(err)
		}
		got, err := schedulingResponse(snapshot, graph)
		if err != nil || got.CancelRequested != cancel || (got.GuardRefusal == "") != passed {
			t.Fatalf("guard verdict changed: %+v, %v", got, err)
		}
		if !passed && reason != "" && got.GuardRefusal != reason {
			t.Fatal("guard reason changed")
		}
	})
}
