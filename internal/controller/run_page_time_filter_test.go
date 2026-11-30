package controller

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestRunPageFiltersByTimeBeforeLoadingRunDetails(t *testing.T) {
	server, _ := engineRuntimeStore(t)
	logSearchCandidate(t, server.Store, "recent", 2, "ci")
	now := time.Now().UTC()
	engineSQL(t, server.Store, `UPDATE runs SET started_at=? WHERE team='a' AND id='recent'`, now.UnixNano())
	if _, err := teststore.SQL(t, server.Store).ExecContext(t.Context(), `UPDATE runs SET started_at=?,request_json=? WHERE team='a' AND id='run'`, now.Add(-time.Hour).UnixNano(), []byte(`{invalid`)); err != nil {
		t.Fatal(err)
	}

	options, _, _ := memberObservationOptions(t, server.Store, nil)
	reader, err := client.NewRunReader(options)
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.ListRuns(t.Context(), controllerwire.RunQuery{Limit: 200, StartedAfter: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Runs) != 1 || page.Runs[0].ID != "recent" || page.Truncated {
		t.Fatalf("recent run page = %+v", page)
	}
	page, err = reader.ListRuns(t.Context(), controllerwire.RunQuery{
		Limit: 200, StartedAfter: now, StartedBefore: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != "recent" {
		t.Fatalf("run page with far-future bound = %+v, %v", page, err)
	}

}

func TestRunPagePaginatesFilteredFinishedRuns(t *testing.T) {
	server, _ := engineRuntimeStore(t)
	now := time.Now().UTC()
	for _, candidate := range []struct {
		id     string
		number int
	}{
		{"first", 2}, {"unfinished", 3}, {"second", 4}, {"failed", 5},
	} {
		logSearchCandidate(t, server.Store, candidate.id, candidate.number, "ci")
	}
	engineSQL(t, server.Store, `UPDATE runs SET status='success',finished_at=? WHERE team='a' AND id IN ('first','second')`, now.UnixNano())
	engineSQL(t, server.Store, `UPDATE runs SET status='failed',finished_at=? WHERE team='a' AND id='failed'`, now.UnixNano())
	options, _, _ := memberObservationOptions(t, server.Store, nil)
	reader, err := client.NewRunReader(options)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"success", "!failed"} {
		query := controllerwire.RunQuery{Limit: 1, Status: status, FinishedAfter: now, FinishedBefore: now}
		for index, want := range []string{"second", "first"} {
			page, err := reader.ListRuns(t.Context(), query)
			if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != want || page.Truncated != (index == 0) {
				t.Fatalf("status %q, want %s: %+v, %v", status, want, page, err)
			}
			query.Cursor = page.NextCursor
		}
	}
}
