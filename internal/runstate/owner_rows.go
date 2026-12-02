package runstate

import (
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// OwnerRows identifies the applied row projection and keeps its owner-local
// index. Base and Allowed are set only on a delta awaiting application.
type OwnerRows struct {
	Version     string
	Base        string
	Allowed     []runspec.NodeID
	SpecOmitted runspec.Hash
	slots       map[runspec.NodeID]int
	allowed     []runspec.NodeID
}

// ApplyOwnerRows validates a controller delta before replacing slots in a
// snapshot owned by the scheduler. The caller must stop using the prior view.
func (snapshot *RunSnapshot) ApplyOwnerRows(update RunSnapshot) error {
	current := snapshot.OwnerRows
	rows := update.OwnerRows
	if rows.Base == "" || rows.Base != current.Version || rows.Version == "" || rows.Version == current.Version || len(update.Nodes) == 0 ||
		snapshot.Run.ID != update.Run.ID || snapshot.Run.PlanHash != update.Run.PlanHash ||
		update.Run.StateSeq < snapshot.Run.StateSeq || len(update.Run.Plan) != 0 && string(update.Run.Plan) != "null" {
		return errors.New("owner delta does not match its snapshot baseline")
	}
	if rows.SpecOmitted != "" {
		if update.Run.Spec != nil || snapshot.Run.Spec == nil || snapshot.Run.Spec.Hash != rows.SpecOmitted {
			return errors.New("owner delta omitted an unknown sealed spec")
		}
		update.Run.Spec = snapshot.Run.Spec
	}
	if current.slots == nil {
		current.slots = make(map[runspec.NodeID]int, len(snapshot.Nodes))
		for i, node := range snapshot.Nodes {
			current.slots[node.Ref.NodeID] = i
			if node.OwnerExecution != nil && node.OwnerExecution.Allowed {
				current.allowed = append(current.allowed, node.Ref.NodeID)
			}
		}
	}
	changed := make(map[runspec.NodeID]int, len(update.Nodes))
	for i, node := range update.Nodes {
		id := node.Ref.NodeID
		slot, known := current.slots[id]
		if _, duplicate := changed[id]; duplicate || !known || node.Ref != snapshot.Nodes[slot].Ref || node.StateSeq < snapshot.Nodes[slot].StateSeq {
			return errors.New("owner delta contains an invalid replacement job")
		}
		changed[id] = i
	}
	nextAllowed := make(map[runspec.NodeID]bool, len(rows.Allowed))
	for _, id := range rows.Allowed {
		slot, known := current.slots[id]
		if !known || nextAllowed[id] {
			return errors.New("owner delta contains an invalid allowed job")
		}
		node := snapshot.Nodes[slot]
		if i, replaced := changed[id]; replaced {
			node = update.Nodes[i]
		}
		if node.OwnerExecution == nil {
			return errors.New("owner delta allowed job has no owner execution")
		}
		nextAllowed[id] = true
	}
	for _, node := range update.Nodes {
		snapshot.Nodes[current.slots[node.Ref.NodeID]] = node
	}
	for _, id := range current.allowed {
		if !nextAllowed[id] {
			setOwnerAllowed(&snapshot.Nodes[current.slots[id]], false)
		}
	}
	for _, id := range rows.Allowed {
		setOwnerAllowed(&snapshot.Nodes[current.slots[id]], true)
	}
	update.Run.Plan = snapshot.Run.Plan
	update.Nodes = snapshot.Nodes
	update.OwnerRows = OwnerRows{Version: rows.Version, slots: current.slots, allowed: rows.Allowed}
	*snapshot = update
	return nil
}

func setOwnerAllowed(node *NodeRow, allowed bool) {
	if node.OwnerExecution == nil || node.OwnerExecution.Allowed == allowed {
		return
	}
	// safety: workers may retain the prior row by value while the owner advances.
	execution := *node.OwnerExecution
	execution.Allowed = allowed
	node.OwnerExecution = &execution
}
