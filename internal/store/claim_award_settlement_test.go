package store

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

func TestIdleAwardGraphHasNoSchedulingDecisions(t *testing.T) {
	random := rand.New(rand.NewPCG(312, 982))
	for range 1000 {
		graph := ScheduleSnapshot{DryRun: random.IntN(2) == 1, SelectionSkips: map[string]string{}}
		for index := range 1 + random.IntN(40) {
			node := ScheduleNode{ID: fmt.Sprintf("job-%d", index), Kind: "work"}
			if index != 0 {
				node.Deps = []string{graph.Nodes[random.IntN(index)].ID}
			}
			switch random.IntN(4) {
			case 0:
				node.Status, node.Claimed = "pending", true
			case 1:
				node.Status, node.Ready = "pending", true
			case 2:
				node.Status, node.Claimed = "running", true
			default:
				node.Status, node.Outcome = "done", []string{"success", "failed", "skipped", "cancelled", "memoized"}[random.IntN(5)]
			}
			if random.IntN(2) == 0 {
				graph.SelectionSkips[node.ID] = "not selected"
			}
			graph.Nodes = append(graph.Nodes, node)
		}
		graph.Nodes[0].Status, graph.Nodes[0].Outcome = "pending", ""
		graph.Nodes[0].Claimed, graph.Nodes[0].Ready = true, false
		if got := Decide(graph); len(got.Nodes) != 0 || got.Outcome != "" {
			t.Fatalf("idle graph with an active award produced %+v", got)
		}
	}
}
