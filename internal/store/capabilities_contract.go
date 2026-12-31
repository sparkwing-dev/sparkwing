package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// CapabilityRecord preserves the complete authority independently of its lookup indexes.
type CapabilityRecord struct {
	Version         int                   `json:"version"`
	Value           capability.Capability `json:"value"`
	Origin          *CapabilityOrigin     `json:"origin,omitempty"`
	StartupOmission *NodeStartupOmission  `json:"startup_omission,omitempty"`
}

// CapabilityOrigin retains the trusted provisioning kind and registration.
type CapabilityOrigin struct {
	AllowedLabels  []string                 `json:"allowed_labels"`
	Personal       bool                     `json:"personal,omitempty"`
	Requirement    *authorityRequirement    `json:"requirement,omitempty"`
	Kind           capability.ProvisionKind `json:"kind"`
	Platform       string                   `json:"platform,omitempty"`
	RegistrationID string                   `json:"registration_id,omitempty"`
}

// Validate rejects incomplete or unknown persisted authority shapes.
func (r CapabilityRecord) Validate() error {
	c := r.Value
	if c.Host != nil && !slices.Contains([]capability.HostKind{capability.HostCloud, capability.HostSelfHosted, capability.HostPersonal, capability.HostHere}, c.Host.Kind) {
		return authorityError(hosterr.IntegrityFailure, "invalid sealed host kind")
	}
	if r.Origin != nil && !validCapabilityOrigin(c, *r.Origin) {
		return authorityError(hosterr.IntegrityFailure, "invalid capability origin")
	}
	if r.Version != 1 || c.Prefix == "" || c.Subject.ID == "" || c.IssuedAt.IsZero() {
		return authorityError(hosterr.IntegrityFailure, "invalid capability envelope")
	}
	if !slices.Contains([]capability.SubjectKind{capability.SubjectAccount, capability.SubjectMachine, capability.SubjectService, capability.SubjectOperator, capability.SubjectLocal, capability.SubjectAnonymous}, c.Subject.Kind) {
		return authorityError(hosterr.IntegrityFailure, "invalid capability subject")
	}
	if c.Audience != capability.Controller && c.Audience != capability.NodeHost {
		return authorityError(hosterr.IntegrityFailure, "invalid capability audience")
	}
	seen := map[capability.Grant]bool{}
	for _, g := range c.Grants {
		if !slices.Contains(capability.Grants(), g) || seen[g] {
			return authorityError(hosterr.IntegrityFailure, "invalid capability grants")
		}
		seen[g] = true
	}
	if c.Parent != nil && !validAuthorityRef(*c.Parent) {
		return authorityError(hosterr.IntegrityFailure, "invalid capability parent")
	}
	if c.ExpiresAt != nil && !c.ExpiresAt.After(c.IssuedAt) {
		return authorityError(hosterr.IntegrityFailure, "invalid capability expiry")
	}
	if c.Team == "" && (c.Binding.Kind != capability.BindingNone || (c.Subject.Kind != capability.SubjectService && c.Subject.Kind != capability.SubjectOperator)) {
		return authorityError(hosterr.IntegrityFailure, "unbound capability has tenant authority")
	}
	switch c.Binding.Kind {
	case capability.BindingNone:
		if c.Binding.RunID != "" || c.Binding.NodeID != "" || c.Binding.Generation != 0 || c.Binding.Holder != "" || c.Binding.Push != nil || c.Binding.Expansion != nil {
			return authorityError(hosterr.IntegrityFailure, "unbound capability has a resource fence")
		}
	case capability.BindingPush:
		if c.Binding.Push == nil || c.Binding.Push.RepositoryKey == "" || c.Binding.Push.Ref == "" || c.Binding.Push.SHA == "" || c.Binding.Push.WorkflowRunID == "" {
			return authorityError(hosterr.IntegrityFailure, "invalid push binding")
		}
	case capability.BindingNode, capability.BindingRun, capability.BindingTrigger:
		if c.Team == "" || c.Binding.RunID == "" || (c.Binding.Kind == capability.BindingNode && c.Binding.NodeID == "") {
			return authorityError(hosterr.IntegrityFailure, "invalid resource binding")
		}
	default:
		return authorityError(hosterr.IntegrityFailure, "unknown capability binding")
	}
	if c.Binding.Generation < 0 || c.Binding.Attempt < 0 {
		return authorityError(hosterr.IntegrityFailure, "invalid capability fence")
	}
	if c.Issuance != capability.Delegate && c.Issuance != capability.Award && c.Issuance != capability.Exchange {
		return authorityError(hosterr.IntegrityFailure, "unknown capability issuance")
	}
	if c.Unit == "" {
		if c.UnitID != "" || c.Purpose != "" || c.Delivery != "" || c.Billing != nil || c.Issuance != capability.Delegate {
			return authorityError(hosterr.IntegrityFailure, "incomplete award identity")
		}
	} else {
		p, ok := awardPolicy(c.Purpose)
		if !ok || p.Unit != c.Unit || c.UnitID == "" || c.Parent == nil || c.Team == "" || c.Billing == nil {
			return authorityError(hosterr.IntegrityFailure, "invalid award identity")
		}
		if _, err := decodeAwardUnit(c.Unit, c.UnitID); err != nil {
			return authorityError(hosterr.IntegrityFailure, "invalid persisted award unit identity")
		}
		if c.Delivery != capability.DeliveryDirect && c.Delivery != capability.DeliveryBootstrap {
			return authorityError(hosterr.IntegrityFailure, "invalid award delivery")
		}
		if c.Delivery == capability.DeliveryBootstrap && !slices.Contains(capability.BootstrapUnits(), c.Unit) {
			return authorityError(hosterr.IntegrityFailure, "invalid bootstrap unit")
		}
		b := c.Billing
		expected := capability.BillingUnit(c.Unit)
		if c.Unit == capability.UnitTrigger {
			expected = capability.BillingHost
		}
		if c.Unit == capability.UnitNode {
			expected = capability.BillingJob
		}
		if b.PayerTeam != c.Team || b.ReservationID == "" || b.ExecutorClass == "" || b.Unit != expected || (b.Start != capability.BillingAtStart && b.Start != capability.BillingAtAward) {
			return authorityError(hosterr.IntegrityFailure, "invalid billing provenance")
		}
	}
	if r.StartupOmission != nil {
		if !validNodeStartupOmission(c, *r.StartupOmission) {
			return authorityError(hosterr.IntegrityFailure, "invalid startup omission binding")
		}
	}
	return nil
}

func isIntegrityError(err error) bool {
	var integrity *apierr.Error
	return errors.As(err, &integrity) && integrity.Code == hosterr.IntegrityFailure
}

func authorityError(code apierr.Code, message string) error {
	if code == hosterr.Forbidden {
		return hosterr.Authorization(hosterr.ReasonMissingGrant, message)
	}
	return &apierr.Error{Code: code, Message: message}
}

func validAuthorityRef(ref capability.AuthorityRef) bool {
	return ref.ID != "" && (ref.Kind == capability.AuthorityCapability || ref.Kind == capability.AuthoritySession)
}

func awardPolicy(purpose capability.AwardPurpose) (capability.AwardPolicy, bool) {
	for _, p := range capability.AwardPolicies() {
		if p.Purpose == purpose {
			return p, true
		}
	}
	return capability.AwardPolicy{}, false
}

func optionalString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func optionalTime(v *time.Time) any {
	if v == nil {
		return nil
	}
	return v.UnixNano()
}

var authorityColumns = []string{"prefix", "team", "subject_kind", "subject_id", "audience", "grants", "issuance", "authority_version", "parent_kind", "parent_id", "award_purpose", "delivery_purpose", "unit_id", "billing_unit", "bind_kind", "bind_run", "bind_node", "bind_generation", "bind_holder", "claim_by", "reserved_pools", "created_at", "expires_at", "revoked_at", "metered", "payer_team", "executor_class", "reservation_id", "billing_start", "unit_kind", "eval_unit_generation", "repo_key", "repo_scope", "ref_scope", "push_sha", "host_kind"}

func authorityProjection(c capability.Capability) ([]any, error) {
	grants, err := json.Marshal(c.Grants)
	if err != nil {
		return nil, err
	}
	pools, err := json.Marshal(c.ReservedPools)
	if err != nil {
		return nil, err
	}
	repos, err := json.Marshal(c.Repositories)
	if err != nil {
		return nil, err
	}
	var parentKind, parentID, billingUnit, payer, executor, reservation, start, expansion any
	metered := int64(0)
	if c.RootMetered {
		metered = 1
	}
	if c.Parent != nil {
		parentKind = string(c.Parent.Kind)
		parentID = c.Parent.ID
	}
	if c.Billing != nil {
		b := c.Billing
		billingUnit = string(b.Unit)
		payer = b.PayerTeam
		executor = b.ExecutorClass
		reservation = b.ReservationID
		start = string(b.Start)
		metered = 0
		if b.Metered {
			metered = 1
		}
	}
	if c.Binding.Expansion != nil {
		expansion = c.Binding.Expansion.Generation
	}
	repo, ref, sha := "", "", ""
	hostKind := ""
	if c.Host != nil {
		hostKind = string(c.Host.Kind)
	}
	if c.Data != nil {
		repo = c.Data.RepositoryKey
		ref = c.Data.WriteRef
	}
	if c.Binding.Push != nil {
		repo = c.Binding.Push.RepositoryKey
		ref = c.Binding.Push.Ref
		sha = c.Binding.Push.SHA
	}
	var generation any
	if c.Binding.Generation != 0 || c.Unit == capability.UnitEval {
		generation = c.Binding.Generation
	}
	return []any{c.Prefix, optionalString(c.Team), string(c.Subject.Kind), c.Subject.ID, string(c.Audience), grants, string(c.Issuance), int64(1), parentKind, parentID, optionalString(string(c.Purpose)), optionalString(string(c.Delivery)), optionalString(c.UnitID), billingUnit, string(c.Binding.Kind), optionalString(c.Binding.RunID), optionalString(c.Binding.NodeID), generation, optionalString(c.Binding.Holder), optionalTime(c.Binding.ClaimBy), pools, c.IssuedAt.UnixNano(), optionalTime(c.ExpiresAt), optionalTime(c.RevokedAt), metered, payer, executor, reservation, start, optionalString(string(c.Unit)), expansion, repo, repos, ref, sha, hostKind}, nil
}

func (op *Operator) persistCapabilityTx(ctx context.Context, tx *storeTx, c capability.Capability, origin *CapabilityOrigin, omission ...*NodeStartupOmission) error {
	record := CapabilityRecord{Version: 1, Value: c, Origin: origin}
	if len(omission) > 0 {
		record.StartupOmission = omission[0]
	}
	if err := record.Validate(); err != nil {
		return err
	}
	if c.Digest == ([32]byte{}) {
		return authorityError(hosterr.IntegrityFailure, "missing bearer digest")
	}
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	values, err := authorityProjection(c)
	if err != nil {
		return err
	}
	values = append(values, hex.EncodeToString(c.Digest[:]), body, c.Subject.ID)
	columns := append(slices.Clone(authorityColumns), "digest", "authority_json", "created_by")
	_, err = tx.execContext(ctx, "INSERT INTO capabilities ("+strings.Join(columns, ",")+") VALUES ("+strings.TrimSuffix(strings.Repeat("?,", len(values)), ",")+")", values...)
	if err == nil {
		tx.insertedAuthorities = append(tx.insertedAuthorities, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: c.Prefix})
	}
	return err
}

// safety: indexed columns may accelerate lookup but cannot add authority to the envelope.
func loadCapabilityTx(ctx context.Context, tx *storeTx, prefix string) (capability.Capability, error) {
	record, err := tx.operator.loadCapabilityRecordTx(ctx, tx, prefix)
	return record.Value, err
}

func (op *Operator) loadCapabilityRecordTx(ctx context.Context, tx *storeTx, prefix string) (CapabilityRecord, error) {
	return op.loadCapabilityRecordAtTx(ctx, tx, prefix, nil)
}

func (op *Operator) loadCapabilityRecordAtTx(ctx context.Context, tx *storeTx, prefix string, sampled *time.Time) (CapabilityRecord, error) {
	query := "SELECT " + capabilityRecordColumns + " FROM capabilities WHERE prefix = ?"
	var row rowScanner
	if sampled != nil && tx.store.usesPostgresClock() && !tx.fixedSnapshot {
		row = tx.queryRowWithClock(ctx, sampled, query, prefix)
	} else {
		row = tx.QueryRowContext(ctx, query, prefix)
	}
	record, err := scanCapabilityRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return CapabilityRecord{}, authorityError(hosterr.Unauthenticated, "authority is unavailable")
	}
	return record, err
}

var capabilityRecordColumns = "digest,authority_json," + strings.Join(authorityColumns, ",")

func scanCapabilityRecord(row rowScanner) (CapabilityRecord, error) {
	var digest string
	var body []byte
	actual := make([]any, len(authorityColumns))
	dest := []any{&digest, &body}
	for i := range actual {
		dest = append(dest, &actual[i])
	}
	if err := row.Scan(dest...); err != nil {
		return CapabilityRecord{}, err
	}
	var record CapabilityRecord
	envelope := struct {
		*CapabilityRecord
		Omission json.RawMessage `json:"startup_omission"`
	}{CapabilityRecord: &record}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return CapabilityRecord{}, authorityError(hosterr.IntegrityFailure, "invalid capability envelope")
	}
	// safety: omission metadata only selects a response shape, so invalid metadata leaves live authority intact.
	var omission NodeStartupOmission
	if len(envelope.Omission) > 0 && json.Unmarshal(envelope.Omission, &omission) == nil && validNodeStartupOmission(record.Value, omission) {
		record.StartupOmission = &omission
	}
	if err := record.Validate(); err != nil {
		return CapabilityRecord{}, err
	}
	expected, err := authorityProjection(record.Value)
	if err != nil {
		return CapabilityRecord{}, err
	}
	for i, v := range actual {
		if !equalProjection(v, expected[i]) {
			return CapabilityRecord{}, authorityError(hosterr.IntegrityFailure, "capability projection mismatch: "+authorityColumns[i])
		}
	}
	bytes, err := hex.DecodeString(digest)
	if err != nil || len(bytes) != sha256.Size {
		return CapabilityRecord{}, authorityError(hosterr.IntegrityFailure, "invalid bearer digest")
	}
	copy(record.Value.Digest[:], bytes)
	return record, nil
}

func equalProjection(a, b any) bool {
	if v, ok := a.([]byte); ok {
		a = string(v)
	}
	if v, ok := b.([]byte); ok {
		b = string(v)
	}
	return reflect.DeepEqual(a, b)
}

type authorityNode struct {
	principal       capability.Principal
	requirement     *authorityRequirement
	memberToken     bool
	startupOmission *NodeStartupOmission
}

func bearerAuthorityNode(ref capability.AuthorityRef, record CapabilityRecord, epoch string) (authorityNode, error) {
	node := authorityNode{principal: capability.Principal{Authority: ref}}
	if record.Value.CredentialEpoch != epoch {
		return node, authorityError(hosterr.Unauthenticated, "credential epoch has ended")
	}
	node.principal.Capability = record.Value
	node.principal.Class = capability.CredentialBearer
	if record.Origin != nil {
		node.requirement = record.Origin.Requirement
		node.memberToken = record.Origin.Kind == capability.ProvisionMember
	}
	if record.StartupOmission != nil {
		omission := *record.StartupOmission
		node.startupOmission = &omission
	}
	return node, nil
}

func (op *Operator) readAuthorityNodeTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef, sessionChild ...authorityNode) (authorityNode, error) {
	return op.readAuthorityNodeAtTx(ctx, tx, ref, nil, sessionChild...)
}

func (op *Operator) readAuthorityNodeAtTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef, sampled *time.Time, sessionChild ...authorityNode) (authorityNode, error) {
	if !validAuthorityRef(ref) {
		return authorityNode{}, authorityError(hosterr.Unauthenticated, "invalid authority reference")
	}
	node := authorityNode{principal: capability.Principal{Authority: ref}}
	if ref.Kind == capability.AuthorityCapability {

		record, err := tx.operator.loadCapabilityRecordAtTx(ctx, tx, ref.ID, sampled)
		if err != nil {
			return node, err
		}
		return bearerAuthorityNode(ref, record, tx.store.credentialEpoch)
	} else {
		var account, parent, credentialEpoch string
		var created, expires, epoch int64
		var revoked sql.NullInt64
		c := capability.Capability{Audience: capability.Controller, Binding: capability.Binding{Kind: capability.BindingNone}}
		var team any
		if len(sessionChild) != 0 {
			team = sessionChild[0].principal.Capability.Team
		}
		query := "SELECT credential_epoch,principal,COALESCE(?,team,''),account_id,capability_prefix,created_at,expires_at,revoked_at,COALESCE((SELECT epoch FROM session_membership_epochs WHERE session_hash=sessions.hash AND team=COALESCE(?,sessions.team)),-1) FROM sessions WHERE hash = ?"
		var row rowScanner
		if sampled != nil && tx.store.usesPostgresClock() && !tx.fixedSnapshot {
			row = tx.queryRowWithClock(ctx, sampled, query, team, team, ref.ID)
		} else {
			row = tx.QueryRowContext(ctx, query, team, team, ref.ID)
		}
		err := row.Scan(&credentialEpoch, &c.Subject.ID, &c.Team, &account, &parent, &created, &expires, &revoked, &epoch)
		if err != nil {
			return node, err
		}
		if credentialEpoch != tx.store.credentialEpoch {
			return node, authorityError(hosterr.Unauthenticated, "credential epoch has ended")
		}
		if account == "" {
			return node, authorityError(hosterr.Unauthenticated, "session identity is unavailable")
		}
		c.Subject = capability.Subject{Kind: capability.SubjectAccount, ID: account}
		c.IssuedAt = time.Unix(0, created).UTC()
		expiry := time.Unix(0, expires).UTC()
		c.ExpiresAt = &expiry
		// A member token keeps its own lifetime. The session still supplies
		// explicit revocation and the immutable membership fence.
		if len(sessionChild) != 0 && sessionChild[0].memberToken {
			c.ExpiresAt = nil
		}
		if revoked.Valid {
			at := time.Unix(0, revoked.Int64).UTC()
			c.RevokedAt = &at
		}
		if parent != "" {
			c.Parent = &capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: parent}
			c.Issuance = capability.Delegate
		}

		node.principal.Capability = c
		node.principal.Class = capability.CredentialSession
		if c.Team != "" {
			node.requirement = &authorityRequirement{Account: account, Epoch: epoch}
		}
	}
	return node, nil
}

func (op *Operator) readAuthorityTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef, lock bool, sessionChild ...authorityNode) (authorityNode, error) {
	if lock {
		if err := tx.operator.lockAuthorityTx(ctx, tx, []capability.AuthorityRef{ref}); err != nil {
			return authorityNode{}, err
		}
	}
	node, err := tx.operator.readAuthorityNodeTx(ctx, tx, ref, sessionChild...)
	if err != nil {
		return node, err
	}
	if !capability.CredentialAlive(node.principal.Capability, tx.now(ctx)) {
		return node, authorityError(hosterr.Unauthenticated, "authority has ended")
	}
	return verifyAuthorityNodeTx(ctx, tx, node)
}

func verifyAuthorityNodeTx(ctx context.Context, tx *storeTx, node authorityNode) (authorityNode, error) {
	c := node.principal.Capability
	if node.requirement != nil {
		if err := checkAuthorityRequirementTx(ctx, tx, c.Team, *node.requirement); err != nil {
			return node, err
		}
	}
	if c.Subject.Kind == capability.SubjectAccount {
		if !node.readsMembership() {
			// safety: no lock covers this account row, so fencedAuthorityNode keeps this node only until the next write.
			var account string
			err := tx.QueryRowContext(ctx, "SELECT id FROM accounts WHERE id=?", c.Subject.ID).Scan(&account)
			return node, err
		}
		var role Role
		if err := tx.QueryRowContext(ctx, "SELECT role FROM memberships WHERE team = ? AND account_id = ?", c.Team, c.Subject.ID).Scan(&role); err != nil {
			return node, err
		}
		if !role.Valid() {
			return node, authorityError(hosterr.Unauthenticated, "membership is unavailable")
		}
		if c.Unit == "" {
			allowed := ScopesForRole(role)
			if c.Data != nil {
				if c.Data.Use == capability.DataRemoteCache && slices.Contains(allowed, scopeRunsWrite) {
					allowed = append(allowed, string(capability.DataRead))
				}
				if c.Data.Use == capability.DataPublish && slices.Contains(allowed, scopeRunsWrite) {
					allowed = append(allowed, string(capability.DataWrite))
				}
			}
			if node.principal.Class == capability.CredentialSession {
				for _, scope := range allowed {
					node.principal.Capability.Grants = append(node.principal.Capability.Grants, capability.Grant(scope))
				}
			}
			node.principal.Capability.Grants = slices.DeleteFunc(slices.Clone(node.principal.Capability.Grants), func(g capability.Grant) bool { return !slices.Contains(allowed, string(g)) })
		}
	}
	return node, nil
}

// readsMembership reports whether an account node's authority depends on
// its team membership rather than on the account alone.
func (node authorityNode) readsMembership() bool {
	c := node.principal.Capability
	return c.Subject.Kind == capability.SubjectAccount && !(c.Team == "" && node.principal.Class == capability.CredentialSession && c.Parent == nil)
}

// perf: a locked resolution discovers, locks, then verifies once; the verified nodes serve later resolutions in the
// same transaction until it sends a statement keepsAuthority does not recognize or rolls back to a savepoint.
func authorityChainTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef, lock bool, writes ...string) ([]authorityNode, error) {
	// perf: read snapshots fix authority and time without acquiring locks to revalidate.
	if lock && !tx.snapshotRead {
		return lockedAuthorityChainTx(ctx, tx, ref, writes)
	}
	return readAuthorityChainTx(ctx, tx, ref, nil)
}

// safety: a supplied leaf comes from this read snapshot and still goes through chain verification.
func readAuthorityChainTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef, leaf *authorityNode) ([]authorityNode, error) {
	_, chain, fresh, err := verifyAuthorityChainTx(ctx, tx, ref, leaf)
	if err != nil {
		return nil, err
	}
	if tx.fixedSnapshot {
		tx.rememberAuthority(fresh)
	}
	return finishAuthorityChainTx(ctx, tx, chain)
}

func lockedAuthorityChainTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef, writes []string) ([]authorityNode, error) {
	// safety: discovery validates the whole chain before locking, so ended authority or lost membership is
	// refused without taking a team row; its reads stand in for the locked verification only when every lock
	// they need was already held, below.
	discovered, chain, fresh, err := verifyAuthorityChainTx(ctx, tx, ref, nil)
	if err != nil {
		return nil, err
	}
	set := authorityChainLocks(tx, lockSet{}, discovered, writes).normalized()
	// safety: discovery acquires no lock, so when this transaction already held every row of the set in at least
	// the mode it needs, discovery read those rows under their locks and is itself the locked verification.
	if heldAuthorityLocks(tx, set) {
		tx.rememberAuthority(fresh)
		return finishAuthorityChainTx(ctx, tx, chain)
	}
	if _, err := finishAuthorityChainTx(ctx, tx, chain); err != nil {
		return nil, err
	}
	if err := acquireLockRows(ctx, tx, set); err != nil {
		return nil, err
	}
	raw, chain, fresh, err := verifyAuthorityChainTx(ctx, tx, ref, nil)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(set.rows, authorityChainLocks(tx, lockSet{}, raw, writes).normalized().rows) {
		return nil, errAuthorityChanged
	}
	// safety: only reads fenced by the lock set they were compared against may be kept.
	tx.rememberAuthority(fresh)
	return finishAuthorityChainTx(ctx, tx, chain)
}

// safety: fresh reads are returned for the caller to keep only once they are fenced by held locks or a fixed
// snapshot; discovery reads never are.
func verifyAuthorityChainTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef, leaf *authorityNode) (raw, chain []authorityNode, fresh []rememberedAuthority, err error) {
	seen := map[capability.AuthorityRef]bool{}
	for {
		if seen[ref] {
			return nil, nil, nil, authorityError(hosterr.IntegrityFailure, "cyclic authority ancestry")
		}
		seen[ref] = true
		sessionChild := ancestrySessionChild(ref, chain)
		key := newAuthorityMemoKey(ref, sessionChild)
		entry, ok := tx.verifiedAuthority[key]
		if !ok {
			var sampled time.Time
			if leaf != nil && len(chain) == 0 {
				entry.raw = *leaf
			} else {
				entry.raw, err = tx.operator.readAuthorityNodeAtTx(ctx, tx, ref, &sampled, sessionChild...)
			}
			if err == nil {
				if sampled.IsZero() {
					sampled = tx.now(ctx)
				}
				if !capability.CredentialAlive(entry.raw.principal.Capability, sampled) {
					err = authorityError(hosterr.Unauthenticated, "authority has ended")
				}
			}
			if err == nil {
				entry.verified, err = verifyAuthorityNodeTx(ctx, tx, entry.raw)
			}
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil, nil, authorityError(hosterr.Unauthenticated, "authority ancestry is unavailable")
			}
			if err != nil {
				return nil, nil, nil, err
			}
			fresh = append(fresh, rememberedAuthority{key: key, entry: entry})
		}
		raw = append(raw, cloneAuthorityNode(entry.raw))
		chain = append(chain, cloneAuthorityNode(entry.verified))
		parent := entry.verified.principal.Capability.Parent
		if parent == nil {
			return raw, chain, fresh, nil
		}
		ref = *parent
	}
}

// safety: checks that depend on time or on the whole chain run on every use, so a remembered node is judged as
// a fresh read would be.
func finishAuthorityChainTx(ctx context.Context, tx *storeTx, chain []authorityNode) ([]authorityNode, error) {
	now := tx.now(ctx)
	for _, node := range chain {
		c := node.principal.Capability
		if !capability.CredentialAlive(c, now) {
			return nil, authorityError(hosterr.Unauthenticated, "authority expired while ancestry was locked")
		}
	}
	for i := len(chain) - 2; i >= 0; i-- {
		child := &chain[i].principal.Capability
		parent := chain[i+1].principal.Capability
		// safety: only a Cloud launcher, which holds no team, may be the parent of a team's credential.
		if child.Team != parent.Team && (parent.Team != "" || !capability.CloudLauncher(parent)) {
			return nil, authorityError(hosterr.Unauthenticated, "authority ancestry crosses teams")
		}
		if chain[i].principal.Class == capability.CredentialSession && (child.Team != parent.Team || child.Subject != parent.Subject || parent.Audience != capability.Controller || parent.Binding.Kind != capability.BindingNone || parent.Unit != "") {
			return nil, authorityError(hosterr.Unauthenticated, "session parent identity differs")
		}
		if child.Issuance == capability.Delegate {
			child.Grants = capability.InheritedGrants(chain[i+1].principal, *child)
		}
		if child.Purpose == capability.PurposeHere && !slices.Contains(parent.Grants, capability.RunsWrite) {
			return nil, authorityError(hosterr.Unauthenticated, "here requester lost run authority")
		}
	}
	if len(chain) == 1 && localPeerRoot(chain[0].principal.Capability) {
		chain[0].principal.Class = capability.CredentialPeer
	}
	return chain, nil
}

// safety: the peer root's bearer never leaves authentication, so the verified local peer is
// its only presentation and every store re-check must judge it as that peer.
func localPeerRoot(c capability.Capability) bool {
	return c.Subject.Kind == capability.SubjectLocal && c.Subject.ID != "" && c.Parent == nil && c.Binding == (capability.Binding{Kind: capability.BindingNone}) && c.Unit == "" && c.Audience == capability.Controller && c.Team == string(DefaultTeam)
}

func discoverAuthorityChainTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef) ([]authorityNode, error) {
	seen := map[capability.AuthorityRef]bool{}
	var chain []authorityNode
	for {
		if seen[ref] {
			return nil, authorityError(hosterr.IntegrityFailure, "cyclic authority ancestry")
		}
		seen[ref] = true
		node, err := tx.operator.readAuthorityNodeTx(ctx, tx, ref, ancestrySessionChild(ref, chain)...)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, authorityError(hosterr.Unauthenticated, "authority ancestry is unavailable")
		}
		if err != nil {
			return nil, err
		}
		chain = append(chain, node)
		if node.principal.Capability.Parent == nil {
			return chain, nil
		}
		ref = *node.principal.Capability.Parent
	}
}

var errAuthorityChanged = errors.New("authority ancestry changed during lock discovery")

func authorityMembershipKeys(chain []authorityNode) []storeLockKey {
	var keys []storeLockKey
	for _, node := range chain {
		c := node.principal.Capability
		if node.readsMembership() {
			keys = append(keys, storeLockKey{tier: lockMembership, keys: [3]string{c.Team, c.Subject.ID}})
		}
		if node.requirement != nil {
			keys = append(keys, storeLockKey{tier: lockMembership, keys: [3]string{c.Team, node.requirement.Account}})
			if node.requirement.MembersCanAddMachines {
				keys = append(keys, storeLockKey{tier: lockTeam, keys: [3]string{c.Team}})
			}
		}
	}
	slices.SortFunc(keys, compareStoreLocks)
	return slices.Compact(keys)
}

// A descendant keeps the team authenticated when it was minted, even if its
// session later selects another team. The per-team epoch is immutable.
func ancestrySessionChild(ref capability.AuthorityRef, chain []authorityNode) []authorityNode {
	if ref.Kind == capability.AuthoritySession && len(chain) != 0 {
		return chain[len(chain)-1:]
	}
	return nil
}

func (op *Operator) lockAuthorityTx(ctx context.Context, tx *storeTx, leaves []capability.AuthorityRef, writes ...string) error {
	return acquireLockSet(ctx, tx, func() lockSet {
		return discoverAuthorityLocks(ctx, tx, leaves, writes...)
	})
}

// ResolveAuthority reads live ancestry and locks it in write transactions.
func (tx *storeTx) ResolveAuthority(ctx context.Context, ref capability.AuthorityRef) (capability.Principal, error) {
	if tx.scheduleAdmission != nil && ref == tx.scheduleAdmission.authority() {
		return tx.scheduleAdmission.resolve(ctx, tx)
	}
	if tx.appAdmission != nil && ref == tx.appAdmission.authority() {
		return tx.appAdmission.resolve(ctx, tx)
	}
	chain, err := authorityChainTx(ctx, tx, ref, true)
	if err != nil {
		return capability.Principal{}, err
	}
	return chain[0].principal, nil
}

type teamAuthority int

const (
	sameTeam teamAuthority = iota
	// safety: a Cloud launcher holds no team and serves every team's work; only claimant paths opt in.
	sameTeamOrCloudLauncher
)

// safety: the one foreign-team refusal for team-scoped store functions;
// TestTeamScopedFunctionsResolveThroughTeam forbids the bare resolvers inside them.
func resolveTeamAuthorityTx(ctx context.Context, tx *storeTx, team Team, ref capability.AuthorityRef, accept teamAuthority) (capability.Principal, error) {
	return teamPrincipal(tx.ResolveAuthority(ctx, ref))(team, accept)
}

func resolveTeamActorTx(ctx context.Context, tx *storeTx, team Team, actor runstate.Actor, accept teamAuthority) (capability.Principal, error) {
	return teamPrincipal(resolveActorTx(ctx, tx, actor))(team, accept)
}

func teamAuthorityChainTx(ctx context.Context, tx *storeTx, team Team, ref capability.AuthorityRef, lock bool, accept teamAuthority) ([]authorityNode, error) {
	chain, err := authorityChainTx(ctx, tx, ref, lock)
	if err != nil {
		return nil, err
	}
	if len(chain) == 0 {
		return nil, bindingRefusal()
	}
	_, err = teamPrincipal(chain[0].principal, nil)(team, accept)
	return chain, err
}

func teamPrincipal(p capability.Principal, err error) func(Team, teamAuthority) (capability.Principal, error) {
	return func(team Team, accept teamAuthority) (capability.Principal, error) {
		if err != nil {
			return capability.Principal{}, err
		}
		if p.Capability.Team != string(team) && !(accept == sameTeamOrCloudLauncher && capability.CloudLauncher(p.Capability)) {
			return capability.Principal{}, bindingRefusal()
		}
		return p, nil
	}
}

func resolveActorTx(ctx context.Context, tx *storeTx, actor runstate.Actor) (capability.Principal, error) {
	if (actor.Authority.Kind == capability.AuthoritySession && actor.CapabilityPrefix != "") || (actor.Authority.Kind == capability.AuthorityCapability && actor.CapabilityPrefix != "" && actor.CapabilityPrefix != actor.Authority.ID) {
		return capability.Principal{}, authorityError(hosterr.Forbidden, "actor authority and fence disagree")
	}
	return resolveProvisionAuthorityTx(ctx, tx, actor.Authority, actor.ConsoleProof)
}

// RevokeAuthority revokes a member's own authority or a tenant administrator's target.
func (t *Tenant) RevokeAuthority(ctx context.Context, actor runstate.Actor, target capability.AuthorityRef) error {
	return t.s.inTx(ctx, func(tx *storeTx) error { return t.revokeAuthorityTx(ctx, tx, actor, target) })
}

func (t *Tenant) revokeAuthorityTx(ctx context.Context, tx *storeTx, actor runstate.Actor, target capability.AuthorityRef) error {
	if err := tx.operator.lockAuthorityTx(ctx, tx, []capability.AuthorityRef{actor.Authority, target}, target.ID); err != nil {
		return err
	}
	p, err := resolveTeamActorTx(ctx, tx, t.team, actor, sameTeam)
	if err != nil {
		return err
	}
	if p.Capability.Binding.Kind != capability.BindingNone {
		return authorityError(hosterr.Forbidden, "revocation requires unbound tenant authority")
	}
	targetNode, err := tx.operator.readAuthorityTx(ctx, tx, target, true)
	if err != nil {
		return err
	}
	if targetNode.principal.Capability.Team != string(t.team) {
		return authorityError(hosterr.Forbidden, "revocation target belongs to another team")
	}
	if err := machineAdministrationTx(ctx, tx, p, targetNode.principal.Capability); err != nil {
		return err
	}
	if !slices.Contains(p.Capability.Grants, capability.TeamAdmin) && p.Authority != target {
		if target.Kind != capability.AuthorityCapability {
			return bindingRefusal()
		}
		if err := bindingTokenTx(ctx, tx, p.Capability, capability.Target{Team: string(t.team), TokenPrefix: target.ID}); err != nil {
			return err
		}
	}
	if err := tx.operator.revokeAuthorityTx(ctx, tx, target); err != nil {
		return err
	}
	return recordMutationAuditTx(ctx, tx, Team(p.Capability.Team), auditPrincipalActor(p), "authority.revoked", string(target.Kind)+":"+target.ID)
}

// RevokeAuthority limits deployment revocation to service and operator roots.
func (o *Operator) RevokeAuthority(ctx context.Context, actor runstate.Actor, target capability.AuthorityRef) error {
	return o.s.inTx(ctx, func(tx *storeTx) error {
		if err := tx.operator.lockAuthorityTx(ctx, tx, []capability.AuthorityRef{actor.Authority, target}, target.ID); err != nil {
			return err
		}
		p, err := resolveActorTx(ctx, tx, actor)
		if err != nil {
			return err
		}
		if !(capability.DeploymentAuthority(p) && slices.Contains(p.Capability.Grants, capability.OperatorTokens)) && !(p.Class == capability.CredentialConsole && slices.Contains(p.Capability.Grants, capability.OperatorConsole)) {
			return authorityError(hosterr.Forbidden, "deployment token authority is required")
		}
		node, err := tx.operator.readAuthorityTx(ctx, tx, target, true)
		if err != nil {
			return err
		}
		c := node.principal.Capability
		if target.Kind != capability.AuthorityCapability || c.Parent != nil || c.Team != "" || (c.Subject.Kind != capability.SubjectService && c.Subject.Kind != capability.SubjectOperator) {
			return authorityError(hosterr.Forbidden, "target is not a deployment root")
		}
		if err := tx.operator.revokeAuthorityTx(ctx, tx, target); err != nil {
			return err
		}
		return recordMutationAuditTx(ctx, tx, Team(p.Capability.Team), auditPrincipalActor(p), "authority.revoked", string(target.Kind)+":"+target.ID)
	})
}

func (op *Operator) revokeAuthorityTx(ctx context.Context, tx *storeTx, ref capability.AuthorityRef) error {
	if err := acquireLockSet(ctx, tx, func() lockSet {
		return discoverAuthorityWrite(ctx, tx, lockSet{}, ref)
	}); err != nil {
		return err
	}
	now := tx.now(ctx)
	tx.noteRevocation()
	if ref.Kind == capability.AuthorityCapability {
		record, err := tx.operator.loadCapabilityRecordTx(ctx, tx, ref.ID)
		if err != nil {
			return err
		}
		record.Value.RevokedAt = &now
		record.StartupOmission = nil
		body, err := json.Marshal(record)
		if err != nil {
			return err
		}
		if _, err := tx.execContext(ctx, "UPDATE capabilities SET revoked_at = ?, authority_json = ? WHERE prefix = ?", now.UnixNano(), body, ref.ID); err != nil {
			return err
		}
	} else {
		if _, err := tx.execContext(ctx, "UPDATE sessions SET revoked_at = ? WHERE hash = ?", now.UnixNano(), ref.ID); err != nil {
			return err
		}
	}
	return nil
}

var _ capability.AuthorityResolver = (*storeTx)(nil)
