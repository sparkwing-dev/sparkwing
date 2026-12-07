package controller

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func TestTeamBillingSliceSecondsDefaultsToSixty(t *testing.T) {
	if got := teamBillingSliceSeconds(store.CreditState{}); got != 60 {
		t.Errorf("zero-valued credit state reports a %d-second slice; want 60", got)
	}
	if got := teamBillingSliceSeconds(store.CreditState{HostedJobSliceSeconds: 180}); got != 180 {
		t.Errorf("configured credit state reports a %d-second slice; want 180", got)
	}
}
