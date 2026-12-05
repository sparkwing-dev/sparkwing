package store

import (
	"maps"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

// safety: a session resolves differently for each child, which fixes its team and its lifetime, so both join the key.
type authorityMemoKey struct {
	ref         capability.AuthorityRef
	childTeam   string
	memberToken bool
}

func newAuthorityMemoKey(ref capability.AuthorityRef, sessionChild []authorityNode) authorityMemoKey {
	key := authorityMemoKey{ref: ref}
	if len(sessionChild) != 0 {
		key.childTeam = sessionChild[0].principal.Capability.Team
		key.memberToken = sessionChild[0].memberToken
	}
	return key
}

// safety: a transaction reuses only chain facts it read while holding the locks that cover them, never an endpoint
// verdict and never across transactions; time, inheritance and each route's scope, target, resource, permit and
// lease checks run on every use, and closing checks stay. An unrecognized or credential-affecting write forgets,
// and a savepoint rollback forgets and trims the acquired-lock list.
type verifiedAuthority struct {
	raw, verified authorityNode
	// safety: set only when every row the verification read stays locked or immutable until commit; a teamless
	// account session also reads its unlocked account row, so it is forgotten on any write as before.
	fenced bool
}

type rememberedAuthority struct {
	key   authorityMemoKey
	entry verifiedAuthority
}

func (t *storeTx) rememberAuthority(reads []rememberedAuthority) {
	if len(reads) == 0 {
		return
	}
	if t.verifiedAuthority == nil {
		t.verifiedAuthority = map[authorityMemoKey]verifiedAuthority{}
	}
	for _, read := range reads {
		t.verifiedAuthority[read.key] = verifiedAuthority{raw: cloneAuthorityNode(read.entry.raw), verified: cloneAuthorityNode(read.entry.verified), fenced: fencedAuthorityNode(read.entry.raw)}
	}
}

// safety: a node's capability or session, membership role and team rows stay locked until commit. A requirement
// also reads membership and session membership epochs, and a teamless account session its account row; no lock
// covers those rows, so such nodes are read again after any write.
func fencedAuthorityNode(node authorityNode) bool {
	return node.requirement == nil && (node.principal.Capability.Subject.Kind != capability.SubjectAccount || node.readsMembership())
}

// safety: a savepoint rollback releases row locks taken after the savepoint, and a write this classifier does
// not recognize may change ancestry rows, so every remembered node is read again afterwards.
func (t *storeTx) forgetAuthority() {
	t.verifiedAuthority = nil
}

// safety: nodes kept across an authority-free write stay locked by this transaction until it commits.
func (t *storeTx) forgetAuthorityAfter(q string) {
	if !keepsAuthority(q) {
		t.forgetAuthority()
		return
	}
	maps.DeleteFunc(t.verifiedAuthority, func(_ authorityMemoKey, entry verifiedAuthority) bool { return !entry.fenced })
}

// safety: only a recognized single INSERT, UPDATE or DELETE on a listed table keeps the memo; every other statement
// forgets it, so no unlisted table is assumed safe. A trigger, rule, view, routine or foreign-key path added to a
// listed table must be shown not to reach an authority row, or the table leaves this list; the closure test
// TestAuthorityFreeWritesReachNoAuthorityTable checks each of those it can see.
var authorityFreeTables = []string{
	"admission_work", "audit_events", "billable_intervals", "billing_awards", "blob_records", "claim_awards",
	"claim_contexts", "cloud_job_capacity", "concurrency_entries", "concurrency_holders", "concurrency_waiters",
	"credit_charges", "credit_grants", "events", "local_run_secrets", "log_streams", "node_attempts", "node_steps",
	"nodes", "pipeline_success_pins", "quota_admission", "run_effects", "run_event_counters",
	"storage_month_usage", "storage_run_usage", "team_first_success",
}

var authorityFreeVerbs = [...]string{"INSERT INTO", "UPDATE", "DELETE FROM"}

// safety: only one statement writing an authority-free table, an advisory lock or a savepoint opened or released
// keeps authority; WITH, several statements, quoted or qualified names and savepoint rollback all forget it.
func keepsAuthority(q string) bool {
	q = strings.TrimSpace(q)
	if strings.Contains(q, ";") {
		return false
	}
	if q == "SELECT pg_advisory_xact_lock(hashtext(?))" {
		return true
	}
	for _, prefix := range [...]string{"SAVEPOINT ", "RELEASE SAVEPOINT "} {
		if name, ok := strings.CutPrefix(q, prefix); ok {
			return identifierLength(name) == len(name) && name != ""
		}
	}
	for _, verb := range authorityFreeVerbs {
		if len(q) <= len(verb) || !strings.EqualFold(q[:len(verb)], verb) || !sqlSpace(q[len(verb)]) {
			continue
		}
		rest := strings.TrimLeft(q[len(verb):], " \t\n\v\f\r")
		end := identifierLength(rest)
		return end != 0 && end < len(rest) && (sqlSpace(rest[end]) || rest[end] == '(') && slices.Contains(authorityFreeTables, rest[:end])
	}
	return false
}

// perf: the write path checks every statement, so the classifier scans bytes rather than allocating a match.
func identifierLength(s string) int {
	n := 0
	for n < len(s) && (s[n] == '_' || 'a' <= s[n] && s[n] <= 'z' || n > 0 && '0' <= s[n] && s[n] <= '9') {
		n++
	}
	return n
}

func sqlSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

// safety: callers own the nodes they receive, so no edit can reach a remembered verification.
func cloneAuthorityNode(node authorityNode) authorityNode {
	node.principal.Capability = cloneCapability(node.principal.Capability)
	node.requirement = clonePointer(node.requirement)
	node.startupOmission = clonePointer(node.startupOmission)
	return node
}

func cloneCapability(c capability.Capability) capability.Capability {
	c.Host = clonePointer(c.Host)
	c.Grants = slices.Clone(c.Grants)
	c.Binding.ClaimBy = clonePointer(c.Binding.ClaimBy)
	c.Binding.Deadline = clonePointer(c.Binding.Deadline)
	c.Binding.Push = clonePointer(c.Binding.Push)
	c.Binding.Expansion = clonePointer(c.Binding.Expansion)
	c.Parent = clonePointer(c.Parent)
	c.ReservedPools = slices.Clone(c.ReservedPools)
	c.Repositories = slices.Clone(c.Repositories)
	c.Children = slices.Clone(c.Children)
	if c.Data != nil {
		data := *c.Data
		data.ReadRefs = slices.Clone(data.ReadRefs)
		c.Data = &data
	}
	c.Billing = clonePointer(c.Billing)
	c.ExpiresAt = clonePointer(c.ExpiresAt)
	c.RevokedAt = clonePointer(c.RevokedAt)
	return c
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
