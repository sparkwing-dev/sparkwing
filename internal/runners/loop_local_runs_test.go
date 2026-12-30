package runners

import (
	"testing"
	"testing/synctest"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
)

func TestALocalRunHoldsItsSlotOnlyWhilePreparing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		units, sample := holdRunnerUnits(t, capability.UnitTrigger, 2, true)
		first := <-units
		synctest.Wait()
		select {
		case <-units:
			t.Fatal("a second run began preparing past the limit")
		default:
		}
		nodehost.Prepared(first.ctx)
		second := <-units
		if used, limit := sample(); used != 1 || limit != 1 {
			t.Errorf("slots = %d/%d while one run prepares, want 1/1", used, limit)
		}

		// safety: the second run holds the only slot, so any wait of the first that took one back would hang here.
		nodehost.AwaitSlot(first.ctx)()(first.ctx)
		resume, stop := nodehost.AdmissionWait(first.ctx)
		if acquired, afterReturn := resume(first.ctx); !acquired || afterReturn != nil {
			t.Error("a prepared run returned a granted job to wait for a slot")
		}
		stop()
		close(first.release)
		close(second.release)
		synctest.Wait()
		if used, _ := sample(); used != 0 {
			t.Errorf("%d slots held after both runs ended", used)
		}
	})
}

func TestAnEnrolledRunnerKeepsItsConfiguredRunLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		units, _ := holdRunnerUnits(t, capability.UnitTrigger, 2, false)
		first := <-units
		nodehost.Prepared(first.ctx)
		synctest.Wait()
		select {
		case <-units:
			t.Error("a second run started past max_concurrent")
		default:
		}
		close(first.release)
		second := <-units
		close(second.release)
	})
}
