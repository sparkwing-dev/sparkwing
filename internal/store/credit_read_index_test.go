package store_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestClaimCreditReadsUseTheirIndexesForALongHistory(t *testing.T) {
	testClaimCreditReadIndexes(t, storetest.OpenSQLite(t), "USING COVERING INDEX idx_credit_charges_team_mode_amount", "USING INDEX idx_billing_awards_unsettled", "SCAN c", "SCAN a", "SCAN billing_awards")
}

func TestPostgresClaimCreditReadsUseTheirIndexesForALongHistory(t *testing.T) {
	testClaimCreditReadIndexes(t, storetest.OpenPostgres(t), "Index Only Scan using idx_credit_charges_team_mode_amount", "idx_billing_awards_unsettled", "Seq Scan on credit_charges", "Seq Scan on billing_awards")
}

// safety: the polling team holds most of the ledger, the shape in which these reads scanned every team's rows.
func testClaimCreditReadIndexes(t *testing.T, st *store.Store, chargeIndex, awardIndex string, scans ...string) {
	store.SeedCreditHistoryForTest(t, st, "history", 20000)
	want := map[string]string{"balance": chargeIndex, "grant split": chargeIndex, "active Cloud vCPU": awardIndex}
	for _, generic := range []bool{false, true} {
		for name, plan := range store.CreditReadPlansForTest(t, st, "history", generic) {
			scanned := slices.ContainsFunc(scans, func(scan string) bool { return strings.Contains(plan, scan) })
			if scanned || !strings.Contains(plan, want[name]) {
				t.Errorf("%s read (generic plan %t) does not use %q:\n%s", name, generic, want[name], plan)
			}
		}
	}
}
