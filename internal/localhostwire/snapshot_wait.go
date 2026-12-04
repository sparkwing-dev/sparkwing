package localhostwire

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"slices"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// SnapshotWaitHeader carries the whole number of milliseconds an owner lets a
// conditional snapshot read (If-None-Match) wait for the snapshot's version to
// change. The controller answers 304 Not Modified when the bound passes with the
// version unchanged. A controller that does not hold snapshot reads ignores it.
const SnapshotWaitHeader = "X-Sparkwing-Snapshot-Wait"

// SpecHeldHeader carries the hash of the sealed spec an owner already holds for the
// run it reads. A controller whose snapshot has that spec sends Run.Spec as null and
// names the hash in SpecOmittedHeader; one that does not omit specs ignores it.
const SpecHeldHeader = "X-Sparkwing-Spec-Held"

// SpecOmittedHeader names the spec hash a snapshot answer left out because the
// owner said it holds that spec. An answer without it carries its spec in full.
const SpecOmittedHeader = "X-Sparkwing-Spec-Omitted"

// RowsHeldHeader opts in to versioned owner rows with "1", or names the ETag
// version of the full owner projection the caller has already applied.
const RowsHeldHeader = "X-Sparkwing-Snapshot-Rows-Held"

// RowsBaseHeader identifies the projection a delta updates. Its absence means
// the body contains the entire node slice.
const RowsBaseHeader = "X-Sparkwing-Snapshot-Rows-Base"

// OwnerSnapshotDelta carries the current non-node fields, replacement node
// rows, and the complete set of jobs eligible to run on this owner.
type OwnerSnapshotDelta struct {
	runstate.RunSnapshot
	Allowed *[]runspec.NodeID `json:"Allowed,omitempty"`
}

// MaxSnapshotWait caps how long a controller holds a snapshot read. It leaves a
// held answer room inside the controller's 30 s write timeout and the client's
// 30 s request timeout, which the hold extends by the same amount.
const MaxSnapshotWait = 25 * time.Second

// SnapshotVersion digests the parts of an owner snapshot an owner acts on: the
// run's sequence and seals, each job's sequence, expansion state and execution
// permission, and each accepted expansion. The controller sends it as the
// snapshot's ETag, and an owner sends it back in If-None-Match.
func SnapshotVersion(snapshot runstate.RunSnapshot) string {
	h := sha256.New()
	run := snapshot.Run
	versionField(h, run.ID)
	versionNumber(h, run.StateSeq)
	spec := ""
	if run.Spec != nil {
		spec = string(run.Spec.Hash)
	}
	versionField(h, spec)
	versionField(h, run.PlanHash)
	nodes := slices.Clone(snapshot.Nodes)
	slices.SortFunc(nodes, func(a, b runstate.NodeRow) int {
		return cmp.Or(cmp.Compare(a.Ref.RunID, b.Ref.RunID), cmp.Compare(a.Ref.NodeID, b.Ref.NodeID))
	})
	versionNumber(h, int64(len(nodes)))
	for _, node := range nodes {
		versionField(h, string(node.Ref.RunID))
		versionField(h, string(node.Ref.NodeID))
		versionNumber(h, node.StateSeq)
		versionField(h, string(node.Expansion))
		executable := int64(0)
		if node.OwnerExecution != nil && node.OwnerExecution.Allowed {
			executable = 1
		}
		versionNumber(h, executable)
	}
	expansions := slices.Clone(snapshot.Expansions)
	slices.SortFunc(expansions, func(a, b runstate.AcceptedExpansionRow) int {
		return cmp.Or(cmp.Compare(a.Source.RunID, b.Source.RunID), cmp.Compare(a.Source.NodeID, b.Source.NodeID), cmp.Compare(a.SourceGeneration, b.SourceGeneration))
	})
	versionNumber(h, int64(len(expansions)))
	for _, expansion := range expansions {
		versionField(h, string(expansion.Source.RunID))
		versionField(h, string(expansion.Source.NodeID))
		versionNumber(h, expansion.SourceGeneration)
		versionField(h, expansion.BodyHash)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func versionField(h hash.Hash, value string) {
	versionNumber(h, int64(len(value)))
	h.Write([]byte(value))
}

func versionNumber(h hash.Hash, value int64) {
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(value)))
}

// LogWaitHeader opts into a bounded wait for a change to a cursor page. Its value is milliseconds.
const LogWaitHeader = "X-Sparkwing-Log-Wait"

// LogHeldHeader says a cursor request used the controller's wait.
const LogHeldHeader = "X-Sparkwing-Log-Held"
