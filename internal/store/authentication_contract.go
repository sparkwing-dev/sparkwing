package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

// ReadAuthentication reads presentation identity, full ancestry, membership and
// target liveness in one committed snapshot with the store clock. Evidence selects
// records but grants no authority. No reusable presentation enters persistence.
func (o *Operator) ReadAuthentication(ctx context.Context, lookup capability.CredentialLookup, evidence capability.RequestEvidence) (capability.AuthenticationSnapshot, error) {
	if lookup.Class == capability.CredentialPeer {
		return o.s.readPeerAuthentication(ctx, lookup, evidence)
	}
	tx, err := o.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return capability.AuthenticationSnapshot{}, err
	}
	defer rollbackOrLog(tx)
	ref, leaf, err := tx.operator.authenticationAuthorityTx(ctx, tx, lookup)
	if err != nil {
		return capability.AuthenticationSnapshot{}, err
	}
	chain, err := readAuthorityChainTx(ctx, tx, ref, leaf)
	if err != nil {
		return capability.AuthenticationSnapshot{}, err
	}
	if chain[0].principal.Capability.Audience != lookup.Audience {
		return capability.AuthenticationSnapshot{}, authorityError(hosterr.Unauthenticated, "credential audience does not match")
	}
	out := capability.AuthenticationSnapshot{}
	for _, node := range chain {
		out.Authorities = append(out.Authorities, capability.AuthorityState{Principal: node.principal})
	}
	out.Binding, err = authenticationBindingTx(ctx, tx, chain[0].principal.Capability)
	if err != nil {
		return capability.AuthenticationSnapshot{}, err
	}
	if err := authenticationResultTx(ctx, tx, chain[0].principal.Capability, evidence, &out.Binding); err != nil {
		return capability.AuthenticationSnapshot{}, err
	}
	out.Now = tx.now(ctx)
	if err := tx.Commit(); err != nil {
		return capability.AuthenticationSnapshot{}, err
	}
	return out, nil
}

// perf: idx_capabilities_subject_root serves this lookup in its own order, which every authenticated request makes.
const subjectRootCapabilitiesSQL = `SELECT prefix FROM capabilities WHERE team=? AND subject_kind=? AND subject_id=? AND parent_id IS NULL ORDER BY created_at,prefix`

func (s *Store) readPeerAuthentication(ctx context.Context, lookup capability.CredentialLookup, evidence capability.RequestEvidence) (capability.AuthenticationSnapshot, error) {
	if lookup.Peer.Kind != capability.SubjectLocal || lookup.Peer.ID == "" || lookup.Digest != ([32]byte{}) || lookup.Audience != "" || evidence.Target.Team != "" && evidence.Target.Team != string(DefaultTeam) {
		return capability.AuthenticationSnapshot{}, authorityError(hosterr.Unauthenticated, "verified local peer required")
	}
	return inTxResult(ctx, s, func(tx *storeTx) (capability.AuthenticationSnapshot, error) {
		var team string
		if err := (&Tenant{s: s, team: DefaultTeam}).lockTeamTx(ctx, tx); err != nil {
			return capability.AuthenticationSnapshot{}, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT name FROM teams WHERE name=? AND NOT EXISTS (SELECT 1 FROM team_deletions WHERE slug=teams.name)`, DefaultTeam).Scan(&team); err != nil {
			return capability.AuthenticationSnapshot{}, err
		}
		ref := capability.AuthorityRef{Kind: capability.AuthorityCapability}
		rows, err := tx.queryContext(ctx, subjectRootCapabilitiesSQL, team, lookup.Peer.Kind, lookup.Peer.ID)
		if err != nil {
			return capability.AuthenticationSnapshot{}, err
		}
		prefixes, err := scanPrefixes(rows)
		if err != nil {
			return capability.AuthenticationSnapshot{}, err
		}
		for _, prefix := range prefixes {
			record, err := tx.operator.loadCapabilityRecordTx(ctx, tx, prefix)
			if err != nil {
				return capability.AuthenticationSnapshot{}, err
			}
			if record.Value.CredentialEpoch == s.credentialEpoch {
				ref.ID = prefix
				break
			}
		}
		if ref.ID == "" {
			err = sql.ErrNoRows
		}
		if errors.Is(err, sql.ErrNoRows) {
			c := capability.Capability{Team: team, Subject: lookup.Peer, Audience: capability.Controller, Binding: capability.Binding{Kind: capability.BindingNone}, Issuance: capability.Delegate, Grants: []capability.Grant{capability.NodesClaim, capability.TriggersClaim}}
			for _, scope := range ScopesForRole(RoleOwner) {
				c.Grants = append(c.Grants, capability.Grant(scope))
			}
			// safety: the peer root bearer must never leave authentication.
			issued, issueErr := persistIssuedCapabilityTx(ctx, tx, c, "", nil)
			if issueErr != nil {
				return capability.AuthenticationSnapshot{}, issueErr
			}
			ref.ID = issued.Capability.Prefix
		} else if err != nil {
			return capability.AuthenticationSnapshot{}, err
		}
		p, err := tx.ResolveAuthority(ctx, ref)
		if err != nil {
			return capability.AuthenticationSnapshot{}, err
		}
		if p.Capability.Subject != lookup.Peer || p.Class != capability.CredentialPeer {
			return capability.AuthenticationSnapshot{}, authorityError(hosterr.Unauthenticated, "invalid local peer authority")
		}
		out := capability.AuthenticationSnapshot{Now: tx.now(ctx), Authorities: []capability.AuthorityState{{Principal: p}}}
		return out, nil
	})
}

func (op *Operator) authenticationAuthorityTx(ctx context.Context, tx *storeTx, lookup capability.CredentialLookup) (capability.AuthorityRef, *authorityNode, error) {
	var ref capability.AuthorityRef
	digest := hex.EncodeToString(lookup.Digest[:])
	switch lookup.Class {
	case capability.CredentialBearer:
		record, err := scanCapabilityRecord(tx.QueryRowContext(ctx, "SELECT "+capabilityRecordColumns+" FROM capabilities WHERE digest=?", digest))
		if errors.Is(err, sql.ErrNoRows) {
			return ref, nil, authorityError(hosterr.Unauthenticated, "credential is unavailable")
		}
		if err != nil {
			return ref, nil, err
		}
		ref = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: record.Value.Prefix}
		if !validAuthorityRef(ref) {
			return ref, nil, authorityError(hosterr.Unauthenticated, "invalid authority reference")
		}
		leaf, err := bearerAuthorityNode(ref, record, tx.store.credentialEpoch)
		return ref, &leaf, err
	case capability.CredentialSession:
		ref.Kind = capability.AuthoritySession
		err := tx.QueryRowContext(ctx, `SELECT hash FROM sessions WHERE hash=?`, digest).Scan(&ref.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ref, nil, authorityError(hosterr.Unauthenticated, "credential is unavailable")
		}
		return ref, nil, err
	default:
		return ref, nil, authorityError(hosterr.Unauthenticated, "credential class has no persisted authentication authority")
	}
}

var _ capability.AuthenticationReader = (*Operator)(nil)
