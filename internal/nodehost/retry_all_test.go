package nodehost

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/storage"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestRetryOfAllJobsRunsEveryJobAfterARestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
	defer cancel()
	original := newStoreHostFixtureOn(t, openStore(t, store.WithPolicies(func(*store.Store) (store.Policies, error) {
		return store.Policies{ResultBlobs: storage.BlobManifests{}}, nil
	})), nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "setup", Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "broken", Needs: []string{"setup"}, Steps: []nodewire.StepSpec{{ID: "body"}}},
	}}, runspec.Options{})
	original.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
		outcome := runstate.NodeSuccess
		if input.NodeID == "broken" {
			outcome = runstate.NodeFailed
		}
		return original.report(ctx, input, outcome)
	})
	if result, err := original.Host.Run(ctx, original.Input); err != nil || result.Outcome != "failed" {
		t.Fatalf("source completion=%+v error=%v", result, err)
	}
	source, err := original.Tenant.ReadRun(ctx, original.Input.RunID)
	if err != nil {
		t.Fatal(err)
	}
	intake := store.IntakeRequest{
		Authority: original.Control.Authority, IdempotencyKey: "retry", RetryMode: "all",
		Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.ID}},
	}
	retry := newStoreOwnerIntakeFixture(t, original.Store, intake)
	replay, err := retry.Tenant.AdmitRun(ctx, intake)
	if err != nil || !replay.Replayed || replay.RunID != retry.Input.RunID {
		t.Fatalf("retry replay=%+v error=%v", replay, err)
	}
	retry.Host.Acquire = original.Host.Acquire
	executed := make(chan string, 2)
	retry.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
		executed <- input.NodeID
		return retry.report(ctx, input, runstate.NodeSuccess)
	})
	if result, err := retry.Host.Run(ctx, retry.Input); err != nil || result.Outcome != "success" {
		t.Fatalf("retry completion=%+v error=%v", result, err)
	}
	close(executed)
	var got []string
	for id := range executed {
		got = append(got, id)
	}
	if want := []string{"setup", "broken"}; !slices.Equal(got, want) {
		t.Fatalf("retry executed %v, want %v", got, want)
	}
	stored, err := retry.Tenant.ReadRun(ctx, retry.Input.RunID)
	if err != nil || !reflect.DeepEqual(stored.Request, source.Request) || !reflect.DeepEqual(stored.Spec, source.Spec) {
		t.Fatalf("retry changed seals: %+v %v", stored, err)
	}
}
