// Package critpath orders a run's ready jobs by the work that still depends on them.
package critpath

// Node is one unfinished job of a run.
type Node struct {
	ID string
	// Deps names the jobs that must finish before this one starts. Finished and unknown jobs are ignored.
	Deps []string
	// Cost is the expected duration in a common unit. An unmeasured graph uses unit costs.
	Cost int64
}

// Rank sums the costs along the longest chain starting at each job, including the job itself.
func Rank(nodes []Node) map[string]int64 {
	index := make(map[string]int, len(nodes))
	for i, node := range nodes {
		index[node.ID] = i
	}
	dependents := make([][]int, len(nodes))
	for i, node := range nodes {
		for _, dep := range node.Deps {
			if j, ok := index[dep]; ok && j != i {
				dependents[j] = append(dependents[j], i)
			}
		}
	}
	const (
		unvisited = iota
		visiting
		done
	)
	state := make([]uint8, len(nodes))
	remaining := make([]int64, len(nodes))
	var visit func(int) int64
	visit = func(i int) int64 {
		switch state[i] {
		case done:
			return remaining[i]
		case visiting:
			// safety: an accepted plan has no cycles; a malformed one must still rank rather than recurse forever.
			return 0
		}
		state[i] = visiting
		var downstream int64
		for _, j := range dependents[i] {
			downstream = max(downstream, visit(j))
		}
		remaining[i], state[i] = max(1, nodes[i].Cost)+downstream, done
		return remaining[i]
	}
	ranks := make(map[string]int64, len(nodes))
	for i, node := range nodes {
		ranks[node.ID] = visit(i)
	}
	return ranks
}
