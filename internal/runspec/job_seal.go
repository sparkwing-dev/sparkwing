package runspec

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// JobSealContent carries the plan-wide facts used by a job projection.
type JobSealContent struct {
	Spec        Spec             `json:"spec"`
	Plan        nodewire.PlanDoc `json:"plan"`
	Identifiers []string         `json:"identifiers"`
}

// JobSealSibling commits to the relative order of two neighboring digests.
type JobSealSibling struct {
	Hash Hash `json:"hash"`
	Left bool `json:"left"`
}

// JobSeal proves that one job belongs to the ordered accepted job digests.
type JobSeal struct {
	Index       int              `json:"index"`
	Count       int              `json:"count"`
	Root        Hash             `json:"root"`
	Digest      Hash             `json:"digest"`
	Siblings    []JobSealSibling `json:"siblings"`
	Identifiers []string         `json:"identifiers"`
}

// JobSealShared projects the common accepted content, keeping the original seals.
func JobSealShared(spec Spec, plan nodewire.PlanDoc, identifiers []string) JobSealContent {
	spec.Resolved.Settings.Jobs = nil
	plan.Jobs = nil
	return JobSealContent{Spec: spec, Plan: plan, Identifiers: identifiers}
}

// HostedJobDigest binds job content to its execution run and shared accepted content.
func HostedJobDigest(run string, sharedHash Hash, job nodewire.JobSpec, settings JobExecutionSettings) (Hash, error) {
	return CanonicalHash(struct {
		Version   int                  `json:"version"`
		RunID     string               `json:"run_id"`
		Shared    Hash                 `json:"shared"`
		Job       nodewire.JobSpec     `json:"job"`
		Execution JobExecutionSettings `json:"execution"`
	}{1, run, sharedHash, job, settings})
}

// BuildHostedJobSeals returns one proof for each digest in accepted plan order.
func BuildHostedJobSeals(digests []Hash) (Hash, []JobSeal, error) {
	if len(digests) == 0 {
		return "", nil, errors.New("hosted job seal requires an accepted job")
	}
	proofs := make([]JobSeal, len(digests))
	leaves := make([]Hash, len(digests))
	for i, digest := range digests {
		value, ok := jobSealBytes(digest)
		if !ok {
			return "", nil, errors.New("invalid hosted job digest")
		}
		proofs[i] = JobSeal{Digest: digest, Index: i, Count: len(digests)}
		leaves[i] = indexedJobLeaf(value, i, len(digests))
	}
	nodes := leaves
	for width := 1; len(nodes) > 1; width *= 2 {
		for i := range proofs {
			index := i / width
			other := min(index^1, len(nodes)-1)
			proofs[i].Siblings = append(proofs[i].Siblings, JobSealSibling{Hash: nodes[other], Left: index%2 == 1})
		}
		var parents []Hash
		for i := 0; i < len(nodes); i += 2 {
			left, _ := jobSealBytes(nodes[i])
			right, _ := jobSealBytes(nodes[min(i+1, len(nodes)-1)])
			parents = append(parents, joinJobSeals(left, right))
		}
		nodes = parents
	}
	root := nodes[0]
	for i := range proofs {
		proofs[i].Root = root
	}
	return root, proofs, nil
}

// VerifyHostedJobSeal validates one job and its common inputs against the promised root.
func VerifyHostedJobSeal(run, node string, root Hash, spec Spec, plan nodewire.PlanDoc, proof JobSeal) error {
	if run == "" || node == "" || len(plan.Jobs) != 1 || plan.Jobs[0].ID != node || root == "" || proof.Root != root || len(proof.Siblings) > 32 {
		return errors.New("compact award has an invalid job seal binding")
	}
	if !slices.IsSorted(proof.Identifiers) || len(spec.Resolved.Settings.Jobs) != 1 {
		return errors.New("compact award has an invalid job projection")
	}
	settings, ok := spec.Resolved.Settings.Jobs[node]
	if !ok {
		return errors.New("compact award has no sealed job settings")
	}
	shared, err := CanonicalHash(JobSealShared(spec, plan, proof.Identifiers))
	if err != nil {
		return err
	}
	digest, err := HostedJobDigest(run, shared, plan.Jobs[0], settings)
	if err != nil || proof.Digest == "" || proof.Digest != digest {
		return errors.New("compact award differs from the sealed job digest")
	}
	if proof.Count < 1 || proof.Index < 0 || proof.Index >= proof.Count {
		return errors.New("compact award has an invalid job proof position")
	}
	value, _ := jobSealBytes(digest)
	digest = indexedJobLeaf(value, proof.Index, proof.Count)
	index, remaining := proof.Index, proof.Count
	for _, sibling := range proof.Siblings {
		if remaining == 1 || sibling.Left != (index%2 == 1) {
			return errors.New("compact award has an invalid job proof position")
		}
		index /= 2
		remaining = remaining/2 + remaining%2
		value, _ := jobSealBytes(digest)
		other, valid := jobSealBytes(sibling.Hash)
		if !valid {
			return errors.New("compact award has an invalid job proof")
		}
		if sibling.Left {
			value, other = other, value
		}
		digest = joinJobSeals(value, other)
	}
	if remaining != 1 {
		return errors.New("compact award has an incomplete job proof")
	}
	if digest != root {
		return errors.New("compact award job proof differs from the accepted root")
	}
	return nil
}

func jobSealBytes(hash Hash) ([sha256.Size]byte, bool) {
	var raw [sha256.Size]byte
	if len(hash) != hex.EncodedLen(len(raw)) {
		return raw, false
	}
	size, err := hex.Decode(raw[:], []byte(hash))
	return raw, err == nil && size == len(raw)
}

func joinJobSeals(left, right [sha256.Size]byte) Hash {
	var input [1 + 2*sha256.Size]byte
	input[0] = 1
	copy(input[1:], left[:])
	copy(input[1+sha256.Size:], right[:])
	sum := sha256.Sum256(input[:])
	return Hash(hex.EncodeToString(sum[:]))
}

func indexedJobLeaf(digest [sha256.Size]byte, index, count int) Hash {
	var input [1 + 16 + sha256.Size]byte
	input[0] = 2
	binary.BigEndian.PutUint64(input[1:9], uint64(index))
	binary.BigEndian.PutUint64(input[9:17], uint64(count))
	copy(input[17:], digest[:])
	sum := sha256.Sum256(input[:])
	return Hash(hex.EncodeToString(sum[:]))
}
