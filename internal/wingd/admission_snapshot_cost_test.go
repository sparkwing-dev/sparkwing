package wingd

import (
	"net/http"
	"strconv"
	"testing"
)

func TestAdmissionSnapshotCost(t *testing.T) {
	const waiterCount = 50
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "holder", 2)))
	for i := range waiterCount {
		input := admissionTestInput(t, "wait-"+strconv.Itoa(i), 2)
		waiter := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
		if waiter.Queued == nil {
			t.Fatalf("request %d was not queued", i)
		}
	}
	allocations := testing.AllocsPerRun(25, func() {
		d.mu.Lock()
		deliveries := d.waiterDeliveriesLocked()
		d.mu.Unlock()
		if got := len(deliveries); got != waiterCount {
			t.Fatalf("got %d deliveries, want %d", got, waiterCount)
		}
	})
	t.Logf("%d-waiter refresh allocations: %.0f", waiterCount, allocations)
	if allocations >= 650 {
		t.Errorf("refresh used %.0f allocations, want fewer than 650", allocations)
	}
}
