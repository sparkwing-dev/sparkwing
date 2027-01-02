package receipt_test

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/orchestrator/receipt"
)

func TestReceiptCarriesTheCodeAnswerOutsideItsHash(t *testing.T) {
	run := fixedRun()
	before := receipt.BuildReceipt(run, nil)
	run.CodeName = "stored-name"
	named := receipt.BuildReceipt(run, nil)
	run.CodeName, run.CodeNameUnknown = "", "stored reason"
	unknown := receipt.BuildReceipt(run, nil)
	if named.CodeName != "stored-name" || named.CodeNameUnknown != "" || unknown.CodeName != "" || unknown.CodeNameUnknown != "stored reason" {
		t.Fatalf("named=%+v unknown=%+v", named, unknown)
	}
	if named.ReceiptSHA != before.ReceiptSHA || unknown.ReceiptSHA != before.ReceiptSHA {
		t.Fatal("the code answer changed an existing receipt hash")
	}
}
