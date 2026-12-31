package store

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Events written at the same instant read back in one order every time,
// ordered by id, because Postgres returns ties in whatever order it likes.
func TestBusinessEventsReadTiesInIDOrder(t *testing.T) {
	st, err := Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	at := time.Unix(1_700_000_000, 0)
	tx, err := st.beginTx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"a", "b", "c", "d", "e"} {
		if err := tx.operator.recordAudit(ctx, tx, auditContext{At: at, Team: DefaultTeam, Actor: auditActor{system: auditController}}, auditCheckout{Outcome: businessEventCheckoutOpened, CheckoutID: subject}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	events, err := st.defaultTenant().BusinessEvents(ctx, businessEventCheckoutOpened, 1000, "")
	if err != nil || len(events) != 5 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	ids := make([]string, len(events))
	for i, ev := range events {
		ids[i] = ev.ID
	}
	if !slices.IsSortedFunc(ids, func(a, b string) int { return strings.Compare(b, a) }) {
		t.Fatalf("tied events read in %v, want descending id order", ids)
	}
}
