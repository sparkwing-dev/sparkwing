package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func repoQueueState() wingwire.QueueState {
	qs := sampleQueueState()
	qs.Holders[0].Repo = "webapp"
	qs.Holders = append(qs.Holders, wingwire.Holder{
		RunID: "run-child", Pipeline: "deploy-child", Repo: "webapp",
		ElapsedMS: 30000,
	})
	qs.Waiters[0].Repo = "api-server"
	qs.Events = &wingwire.EventsWindow{
		WindowMS:     24 * 60 * 60 * 1000,
		Runs:         142,
		MedianWaitMS: 4000,
		Contended:    3,
	}
	return qs
}

func TestRenderQueue_PrettyShowsRepoColumn(t *testing.T) {
	var buf bytes.Buffer
	if err := renderQueue(&buf, repoQueueState(), "pretty"); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"REPO", "webapp", "api-server"} {
		if !strings.Contains(out, want) {
			t.Fatalf("pretty output missing %q:\n%s", want, out)
		}
	}
}

func TestRenderQueue_PrettyRendersRepolessRowsAsDash(t *testing.T) {
	var buf bytes.Buffer
	if err := renderQueue(&buf, sampleQueueState(), "pretty"); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	holderLine := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "run-holder") {
			holderLine = line
		}
	}
	if holderLine == "" || !strings.Contains(holderLine, "-") {
		t.Fatalf("repo-less holder row should carry a dash:\n%s", out)
	}
}

func TestRenderQueue_PrettyEventsLineOmitsZeroCategories(t *testing.T) {
	var buf bytes.Buffer
	if err := renderQueue(&buf, repoQueueState(), "pretty"); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "last 24h: 142 runs, median wait 4s, 3 contended") {
		t.Fatalf("events line missing or wrong:\n%s", out)
	}
	if strings.Contains(out, "cancellation") {
		t.Fatalf("zero category rendered:\n%s", out)
	}
}

func TestRenderQueue_PrettyOmitsEventsLineWithoutWindow(t *testing.T) {
	var buf bytes.Buffer
	if err := renderQueue(&buf, sampleQueueState(), "pretty"); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), "last 24h") {
		t.Fatalf("events line rendered without a window:\n%s", buf.String())
	}
}

func TestFmtEventsLine_SingularAndPluralForms(t *testing.T) {
	line := fmtEventsLine(&wingwire.EventsWindow{
		WindowMS: 24 * 60 * 60 * 1000, Runs: 1, MedianWaitMS: 500,
		Cancellations: 2, Contended: 3,
	})
	want := "last 24h: 1 run, median wait 1s, 2 cancellations, 3 contended"
	if line != want {
		t.Errorf("fmtEventsLine = %q, want %q", line, want)
	}
	if got := fmtEventsLine(nil); got != "" {
		t.Errorf("nil window = %q, want empty", got)
	}
}

func TestRenderQueue_JSONCarriesRepoAndEvents(t *testing.T) {
	var buf bytes.Buffer
	if err := renderQueue(&buf, repoQueueState(), "json"); err != nil {
		t.Fatalf("render json: %v", err)
	}
	var got wingwire.QueueState
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("json invalid: %v", err)
	}
	if got.Holders[0].Repo != "webapp" || got.Waiters[0].Repo != "api-server" {
		t.Errorf("repo fields lost: %+v", got)
	}
	if got.Events == nil || got.Events.Runs != 142 || got.Events.Contended != 3 {
		t.Errorf("events window lost: %+v", got.Events)
	}
}

func TestRenderQueue_PlainCarriesRepo(t *testing.T) {
	var buf bytes.Buffer
	if err := renderQueue(&buf, repoQueueState(), "plain"); err != nil {
		t.Fatalf("render plain: %v", err)
	}
	out := buf.String()
	var holderRec, waiterRec string
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "holder\trun-holder"):
			holderRec = line
		case strings.HasPrefix(line, "waiter\t"):
			waiterRec = line
		}
	}
	if !strings.Contains(holderRec, "\twebapp\t") {
		t.Errorf("holder record missing repo: %q", holderRec)
	}
	if !strings.Contains(waiterRec, "\tapi-server\t") {
		t.Errorf("waiter record missing repo: %q", waiterRec)
	}
}
