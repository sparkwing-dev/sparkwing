package nodehost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

func TestChildAwaitFinishingAfterTheExecutorStopsResumesWithACancelledContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var resumed bool
		var resumedErr error
		parent := WithAwaitSlot(t.Context(), func() func(context.Context) {
			return func(ctx context.Context) { resumed, resumedErr = true, ctx.Err() }
		})
		_, activity, stop := executorProgressContext(parent, time.Minute)
		routes, service, auth := serviceFixture(t)
		service.activity = &nativeProcessActivity{activity: activity}
		entered, finish := make(chan struct{}), make(chan struct{})
		service.AwaitChild = func(_ context.Context, _ capability.Authorized, run, _ string, _ time.Duration) (ProcessChildResult, error) {
			close(entered)
			<-finish
			return ProcessChildResult{RunID: run, Status: "success"}, nil
		}
		done := make(chan error, 1)
		for _, endpoint := range routes.endpoints {
			if endpoint.Pattern != "/node/v1/children/{run}/await" {
				continue
			}
			go func() {
				request := httptest.NewRequest(http.MethodGet, "/node/v1/children/child/await?wait_ms=60000", nil).WithContext(t.Context())
				request.SetPathValue("run", "child")
				done <- endpoint.Handle(httptest.NewRecorder(), request, auth)
			}()
		}
		<-entered
		stop()
		if resumed {
			t.Fatal("the slot was resumed before the child wait returned")
		}
		close(finish)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !resumed || resumedErr == nil {
			t.Fatalf("a child wait that outlived its executor resumed = %v with context error %v; the runner must see a cancelled context", resumed, resumedErr)
		}
	})
}
