package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func BenchmarkSnapshotResponse(b *testing.B) {
	snapshot := runstate.RunSnapshot{Nodes: make([]runstate.NodeRow, 4)}
	data, err := json.Marshal(snapshot)
	if err != nil {
		b.Fatal(err)
	}
	client := &engineClient{}
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		var result runstate.RunSnapshot
		response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}
		if _, err := client.readResponse(response, &result); err != nil {
			b.Fatal(err)
		}
	}
}

func ownerSnapshotFixture(tb testing.TB, jobs int) []byte {
	tb.Helper()
	at := time.Date(2026, 11, 30, 17, 40, 0, 0, time.UTC)
	run := runspec.RunID("run-01JQ8Z3N5V7KX2M4P6R8T0W2Y4")
	snapshot := runstate.RunSnapshot{StoreNow: at}
	snapshot.Run.Team = "team-01JQ8Z3N5V"
	snapshot.Run.ID = string(run)
	snapshot.Run.Number = 4812
	snapshot.Run.Pipeline = "ci"
	snapshot.Run.CreatedAt = at
	snapshot.Run.StartedAt = &at
	snapshot.Run.PlanHash = strings.Repeat("ab", 32)
	snapshot.Run.StateDigest = strings.Repeat("cd", 32)
	snapshot.Run.Plan = json.RawMessage(`{"pipeline":"ci","jobs":` + fmt.Sprint(jobs) + `}`)
	for n := range jobs {
		id := runspec.NodeID(fmt.Sprintf("test-shard-%04d", n))
		spec := fmt.Sprintf(`{"id":%q,"name":"test shard %d of %d","needs":["build","lint"],"runs_on":{"labels":["linux","amd64"]},"timeout_ms":600000,"retries":1,"env":{"SHARD":"%d","SHARDS":"%d"},"steps":[{"name":"test","run":"go test ./... -run Shard%d"}]}`, id, n, jobs, n, jobs, n)
		snapshot.Nodes = append(snapshot.Nodes, runstate.NodeRow{
			Ref:            runspec.NodeRef{RunID: run, NodeID: id},
			Status:         runstate.StatusPending,
			ReadyAt:        &at,
			QueueStartedAt: &at,
			StateSeq:       int64(n + 1),
			StateDigest:    strings.Repeat("ef", 32),
			Spec:           json.RawMessage(spec),
			SpecHash:       strings.Repeat("01", 32),
			OutputRecord:   &blob.RecordKey{Team: "team-01JQ8Z3N5V", Name: string(id) + "/output"},
		})
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

func BenchmarkOwnerSnapshotResponse(b *testing.B) {
	for _, jobs := range []int{145, 600} {
		data := ownerSnapshotFixture(b, jobs)
		b.Run(fmt.Sprintf("jobs=%d/bytes=%d", jobs, len(data)), func(b *testing.B) {
			client := &engineClient{}
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				var result runstate.RunSnapshot
				response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}
				if _, err := client.readResponse(response, &result); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestSnapshotResponseRefusesAmbiguousNestedFields(t *testing.T) {
	snapshot := runstate.RunSnapshot{Nodes: make([]runstate.NodeRow, 1)}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []struct{ name, from, to string }{
		{"valid", "", ""},
		{"duplicate", `"StateSeq":0`, `"StateSeq":0,"StateSeq":0`},
		{"escaped duplicate", `"StateSeq":0`, `"StateSeq":0,"StateSe\u0071":0`},
		{"case", `"StateSeq":0`, `"stateseq":0`},
		{"null", `"StateSeq":0`, `"StateSeq":null`},
		{"missing", `"StateSeq":0,`, ``},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			body := string(data)
			if mutation.name != "valid" {
				body = strings.Replace(body, mutation.from, mutation.to, 1)
				if body == string(data) {
					t.Fatal("mutation did not change fixture")
				}
			}
			var result runstate.RunSnapshot
			response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
			_, err := (&engineClient{}).readResponse(response, &result)
			if (err == nil) != (mutation.name == "valid") {
				t.Fatalf("response validation: %v", err)
			}
		})
	}
}
