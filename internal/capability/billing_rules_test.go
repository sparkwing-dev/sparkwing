package capability

import "testing"

//sparkwing:critical
func TestBillingMinimumsMatchContract(t *testing.T) {
	want := map[BillingUnit]int64{
		BillingPlan: 0,
		BillingEval: 0,
		BillingJob:  60,
		BillingHost: 60,
	}
	for _, rule := range billingRules {
		minimum, ok := want[rule.Unit]
		if !ok || rule.MinimumSeconds != minimum {
			t.Errorf("invalid billing rule: %+v", rule)
		}
		delete(want, rule.Unit)
	}
	if len(want) != 0 {
		t.Fatalf("missing billing rules: %v", want)
	}
}
