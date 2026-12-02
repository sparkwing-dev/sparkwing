package store_test

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestEventCounterUpgradeKeepsSequenceAndRetainedBytes(t *testing.T) {
	target := storetest.New(t)
	before := target.Open(t)
	ctx := t.Context()
	if _, err := before.DB().ExecContext(ctx, `INSERT INTO teams(name,created_at,updated_at) VALUES ('events',1,1)`); err != nil {
		t.Fatal(err)
	}
	tenant, err := before.ForTeam(ctx, "events")
	if err != nil {
		t.Fatal(err)
	}
	if err := tenant.TestOnlySeedRun(ctx, store.Run{RunSummary: runstate.RunSummary{ID: "run", Pipeline: "ci", Status: "running"}}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`UPDATE runs SET event_count=7,event_bytes=41 WHERE team='events' AND id='run'`,
		`INSERT INTO events(team,run_id,seq,kind,ts) VALUES ('events','run',7,'kept',1)`,
	} {
		if _, err := before.DB().ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	store.RewindEventCountersForTest(t, before)
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}
	after := target.Open(t)
	tenant, err = after.ForTeam(ctx, "events")
	if err != nil {
		t.Fatal(err)
	}
	if err := tenant.AppendEvent(ctx, "run", "", "note", []byte("abc")); err != nil {
		t.Fatal(err)
	}
	events, err := tenant.ListEventsAfter(ctx, "run", 6, 10)
	if err != nil || len(events) != 2 || events[0].Seq != 7 || events[1].Seq != 8 {
		t.Fatalf("event sequence after upgrade: %+v, %v", events, err)
	}
	standing, err := tenant.StorageStanding(ctx)
	if err != nil || standing.EventBytes != 48 {
		t.Fatalf("retained bytes after upgrade: %+v, %v", standing, err)
	}
}
