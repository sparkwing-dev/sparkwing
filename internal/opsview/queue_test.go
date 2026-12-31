package opsview

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestRenderQueuePretty_ReportsCappedLedgerAvailability(t *testing.T) {
	qs := wingwire.QueueState{
		Resources: []wingwire.ResourceState{
			{Key: "cores", Capacity: 2, Held: 1.999, Reserved: 2, External: 4.07, ExternalSource: wingwire.ExternalMeasured, Available: 0.001},
		},
		Holders: []wingwire.Holder{{RunID: "run-a", Resources: wingwire.HostResources{Cores: 1}}},
		Waiters: []wingwire.Waiter{{RunID: "run-b", Position: 1, Resources: wingwire.HostResources{Cores: 5}}},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, qs, "pretty"); err != nil {
		t.Fatalf("render pretty: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Capacity, In use, and Available come from the budgeted ledger. Reserved and External describe the whole machine. By default, external CPU counts against the reserve first.") {
		t.Fatalf("missing legend line:\n%s", out)
	}
	if !strings.Contains(out, "\nRunning\n") || !strings.Contains(out, "\nQueued\n") {
		t.Fatalf("missing Running/Queued section headers:\n%s", out)
	}
	cap, held, reserved, external, available, ok := parseCoresRow(out)
	if !ok {
		t.Fatalf("no cores row parsed from:\n%s", out)
	}
	if cap != 2 || held != 1.999 || reserved != 2 || external != 4.07 || available != 0.001 {
		t.Fatalf("unexpected resource row:\n%s", out)
	}
}

func TestExternalAmountDistinguishesUnknownAndUnattributed(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
		external           float64
	}{
		{name: "missing measurement", want: "unknown"},
		{name: "unmeasured", source: wingwire.ExternalUnmeasured, want: "unmeasured"},
		{name: "measured", source: wingwire.ExternalMeasured, external: 1.25, want: "1.25"},
		{name: "unattributed", source: wingwire.ExternalUnattributed, external: 1.25, want: "1.25 (unattributed)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := externalAmount(wingwire.ResourceState{Key: "cores", External: tc.external, ExternalSource: tc.source})
			if got != tc.want {
				t.Fatalf("ExternalAmount() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRenderQueuePretty_UsesDisplayRunID(t *testing.T) {
	qs := wingwire.QueueState{
		Holders: []wingwire.Holder{
			{
				RunID:         "run-1",
				ParticipantID: "internal-holder",
				DisplayRunID:  "run-1/build",
				Resources:     wingwire.HostResources{Cores: 1},
			},
		},
		Waiters: []wingwire.Waiter{
			{
				RunID:          "run-2",
				ParticipantID:  "internal-waiter",
				DisplayRunID:   "run-2/test",
				Position:       1,
				Priority:       50,
				Resources:      wingwire.HostResources{Cores: 1},
				BlockingReason: "needs 1.0 cores; 0.0 available",
			},
		},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, qs, "pretty"); err != nil {
		t.Fatalf("render pretty: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"run-1/build", "run-2/test"} {
		if !strings.Contains(out, want) {
			t.Fatalf("pretty queue omitted %q:\n%s", want, out)
		}
	}
	for _, internal := range []string{"internal-holder", "internal-waiter"} {
		if strings.Contains(out, internal) {
			t.Fatalf("pretty queue leaked participant id %q:\n%s", internal, out)
		}
	}
	if !strings.Contains(out, "POS  PRI") || !strings.Contains(out, "1    50") {
		t.Fatalf("pretty queue omitted priority column:\n%s", out)
	}
}

func TestRenderQueuePlain_IncludesParticipantAndDisplayIdentity(t *testing.T) {
	qs := wingwire.QueueState{
		Holders: []wingwire.Holder{
			{
				RunID:         "run-1",
				ParticipantID: "internal-holder",
				DisplayRunID:  "run-1/build",
				Resources:     wingwire.HostResources{Cores: 1},
			},
		},
		Waiters: []wingwire.Waiter{
			{
				RunID:         "run-1",
				ParticipantID: "internal-waiter",
				DisplayRunID:  "run-1/test",
				Position:      1,
				Priority:      50,
				Resources:     wingwire.HostResources{Cores: 1},
			},
		},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, qs, "plain"); err != nil {
		t.Fatalf("render plain: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"holder\trun-1\tinternal-holder\trun-1/build",
		"waiter\t1\trun-1\tinternal-waiter\trun-1/test",
		"\t50\t",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("plain queue omitted %q:\n%s", want, out)
		}
	}
}

func parseCoresRow(out string) (cap, held, reserved, external, available float64, ok bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 6 || fields[0] != "cores" {
			continue
		}
		nums := make([]float64, 5)
		for i := 0; i < 5; i++ {
			v, err := strconv.ParseFloat(fields[i+1], 64)
			if err != nil {
				return 0, 0, 0, 0, 0, false
			}
			nums[i] = v
		}
		return nums[0], nums[1], nums[2], nums[3], nums[4], true
	}
	return 0, 0, 0, 0, 0, false
}

func TestRenderQueue_JSONRoundTrips(t *testing.T) {
	want := wingwire.QueueState{
		DaemonVersion: "v9.9.9",
		Resources:     []wingwire.ResourceState{{Key: "cores", Capacity: 8, Held: 2, Available: 6}},
		Holders:       []wingwire.Holder{{RunID: "run-a", ElapsedMS: 1000}},
		Waiters:       []wingwire.Waiter{{RunID: "run-b", Position: 1, Priority: 25}},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, want, "json"); err != nil {
		t.Fatalf("render json: %v", err)
	}
	var got wingwire.QueueState
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("json is not a QueueState: %v", err)
	}
	if got.DaemonVersion != "v9.9.9" || len(got.Holders) != 1 || got.Holders[0].RunID != "run-a" {
		t.Fatalf("round-trip lost fields: %+v", got)
	}
	if len(got.Waiters) != 1 || got.Waiters[0].Priority != 25 {
		t.Fatalf("round-trip lost waiter priority: %+v", got.Waiters)
	}
}

func TestRenderQueuePretty_ShowsCapacityChangeAndRunners(t *testing.T) {
	qs := wingwire.QueueState{
		CapacityChange: &wingwire.CapacityChange{FromCores: 4, ToCores: 8},
		Runners:        []wingwire.RunnerHeadroom{{Name: "host-7", Cores: 3.5, QueueDepth: 2}},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, qs, "pretty"); err != nil {
		t.Fatalf("render pretty: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "capacity changed: 4 -> 8 cores") {
		t.Fatalf("pretty view omits the capacity-change header:\n%s", out)
	}
	if !strings.Contains(out, "host-7") || !strings.Contains(out, "RUNNER") {
		t.Fatalf("pretty view omits the runner headroom table:\n%s", out)
	}
}

func TestRenderQueuePretty_ExplainsSoftCoreAllowance(t *testing.T) {
	qs := wingwire.QueueState{
		Resources: []wingwire.ResourceState{
			{Key: "cores", Capacity: 10, Held: 12.881, Reserved: 4, External: 5},
		},
		Holders: []wingwire.Holder{
			{RunID: "run-pinned", Resources: wingwire.HostResources{Cores: 9.5}, CostSource: "pin"},
			{RunID: "run-guessed", Resources: wingwire.HostResources{Cores: 3.381}, CostSource: "measured"},
		},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, qs, "pretty"); err != nil {
		t.Fatalf("render pretty: %v", err)
	}
	out := buf.String()
	note := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "soft-core allowance:") {
			note = line
		}
	}
	if note == "" {
		t.Fatalf("over-capacity view omits the soft-core allowance:\n%s", out)
	}
	for _, want := range []string{"12.88", "10", "below capacity and at or below machine headroom", "at most one grant", "run-guessed (measured)"} {
		if !strings.Contains(note, want) {
			t.Fatalf("allowance note omits %q: %s", want, note)
		}
	}
	if strings.Contains(note, "run-pinned") {
		t.Fatalf("pinned holder listed as priced from an estimate: %s", note)
	}
}

func TestRenderQueuePretty_NoSoftCoreNoteWithinCapacity(t *testing.T) {
	qs := wingwire.QueueState{
		Resources: []wingwire.ResourceState{
			{Key: "cores", Capacity: 10, Held: 4, Available: 6},
		},
		Holders: []wingwire.Holder{
			{RunID: "run-guessed", Resources: wingwire.HostResources{Cores: 4}, CostSource: "measured"},
		},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, qs, "pretty"); err != nil {
		t.Fatalf("render pretty: %v", err)
	}
	if strings.Contains(buf.String(), "soft-core") {
		t.Fatalf("within capacity the view explains an allowance it did not use:\n%s", buf.String())
	}
}

func TestRenderQueuePretty_NoSoftCoreNoteForPinnedOvercommit(t *testing.T) {
	qs := wingwire.QueueState{
		Resources: []wingwire.ResourceState{
			{Key: "cores", Capacity: 10, Held: 12},
		},
		Holders: []wingwire.Holder{
			{RunID: "run-pinned", Resources: wingwire.HostResources{Cores: 12}, CostSource: "pin"},
		},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, qs, "pretty"); err != nil {
		t.Fatalf("render pretty: %v", err)
	}
	if strings.Contains(buf.String(), "soft-core") {
		t.Fatalf("a pinned grant over capacity is blamed on the allowance:\n%s", buf.String())
	}
}

func TestRenderQueuePlain_OmitsSoftCoreNote(t *testing.T) {
	qs := wingwire.QueueState{
		Resources: []wingwire.ResourceState{
			{Key: "cores", Capacity: 10, Held: 12.881, Reserved: 4, External: 5},
		},
		Holders: []wingwire.Holder{
			{RunID: "run-guessed", Resources: wingwire.HostResources{Cores: 12.881}, CostSource: "measured"},
		},
	}
	var buf bytes.Buffer
	if err := RenderQueue(&buf, qs, "plain"); err != nil {
		t.Fatalf("render plain: %v", err)
	}
	if strings.Contains(buf.String(), "soft-core") {
		t.Fatalf("machine output gained the allowance note:\n%s", buf.String())
	}
}

func TestRenderQueuePlainKeepsHostileTextInItsCell(t *testing.T) {
	const hostile = "a\tb\nholder\x1b[2J"
	qs := wingwire.QueueState{
		AdmissionMode: hostile, IgnoreExternal: true,
		Resources: []wingwire.ResourceState{{Key: hostile}},
		Budget:    &wingwire.BudgetState{Source: hostile, Origin: hostile},
		Holders: []wingwire.Holder{{
			RunID: hostile, ParticipantID: hostile, DisplayRunID: hostile, Pipeline: hostile, Repo: hostile,
			Origin: hostile, CostSource: hostile, Semaphores: []string{hostile},
		}},
		Waiters: []wingwire.Waiter{{
			RunID: hostile, ParticipantID: hostile, DisplayRunID: hostile, Pipeline: hostile, Repo: hostile,
			Origin: hostile, CostSource: hostile, WaitingOn: []string{hostile}, BlockingReason: hostile,
		}},
		Runners: []wingwire.RunnerHeadroom{{Name: hostile}},
	}
	var out bytes.Buffer
	if err := RenderQueue(&out, qs, "plain"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Error("a terminal escape reached the output")
	}
	cells := map[string]int{"admission": 2, "external": 3, "resource": 7, "budget": 8, "unmeasured-waiters": 2, "holder": 14, "waiter": 16, "runner": 5}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != len(cells) {
		t.Errorf("plain queue has %d lines, want %d:\n%q", len(lines), len(cells), lines)
	}
	for _, line := range lines {
		row := strings.Split(line, "\t")
		if len(row) != cells[row[0]] {
			t.Errorf("row %q has %d cells, want %d", line, len(row), cells[row[0]])
		}
	}
}
