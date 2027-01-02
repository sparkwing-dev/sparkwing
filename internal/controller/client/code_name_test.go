package client

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
)

func TestListedRunsKeepTheCodeAnswer(t *testing.T) {
	page := listedRuns(controllerwire.RunSummaryPage{Runs: []controllerwire.RunSummary{{CodeName: "stored-name"}, {CodeNameUnknown: "stored reason"}}})
	if page.Runs[0].CodeName != "stored-name" || page.Runs[1].CodeNameUnknown != "stored reason" {
		t.Fatalf("runs = %+v", page.Runs)
	}
}
