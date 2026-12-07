package store

import (
	"context"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

// ClaimProfileResolver supplies enrolled placement facts.
// Implementations bind results to the authenticated principal and its live root;
// granted identity, pools and repository authority come from persisted registration
// and capability facts, never from claim labels or process environment.
// ResolveClaimProfile runs inside a store transaction and must not mutate store state.
type ClaimProfileResolver interface {
	ResolveClaimProfile(context.Context, capability.Principal) (match.Profile, error)
}

// ReadClaimProfile supplies controller claim observations from the same enrollment
// owner used by transactional matching. Claims re-read registration at award time.
func (o *Operator) ReadClaimProfile(ctx context.Context, authority capability.AuthorityRef) (match.Profile, error) {
	tx, err := o.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return match.Profile{}, err
	}
	defer rollbackOrLog(tx)
	chain, err := authorityChainTx(ctx, tx, authority, false)
	if err != nil {
		return match.Profile{}, err
	}
	profile, err := claimProfileFromChainTx(ctx, tx, chain)
	if err != nil {
		return match.Profile{}, err
	}
	return profile, tx.Commit() //nolint:contextcheck // Commit uses the context captured by beginSnapshotReadTx.
}

// ReadCloudClaimInputs reads preflight identity and placement in one PostgreSQL read snapshot.
// The caller must still enter the claim writer, which revalidates enrollment and authority.
func (o *Operator) ReadCloudClaimInputs(ctx context.Context, ref capability.AuthorityRef) (capability.Principal, match.Profile, bool, error) {
	if o.s.dialect != DialectPostgres {
		return capability.Principal{}, match.Profile{}, false, nil
	}
	tx, err := o.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return capability.Principal{}, match.Profile{}, false, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginSnapshotReadTx.
	chain, err := authorityChainTx(ctx, tx, ref, false)
	if err != nil {
		return capability.Principal{}, match.Profile{}, false, err
	}
	principal := chain[0].principal
	if !capability.CloudLauncher(principal.Capability) {
		return capability.Principal{}, match.Profile{}, false, nil
	}
	profile, err := claimProfileFromChainTx(ctx, tx, chain)
	if err != nil {
		return capability.Principal{}, match.Profile{}, true, err
	}
	return principal, profile, true, tx.Commit() //nolint:contextcheck // Commit uses the context captured by beginSnapshotReadTx.
}

func claimProfileFromChainTx(ctx context.Context, tx *storeTx, chain []authorityNode) (match.Profile, error) {
	principal := chain[0].principal
	var profile match.Profile
	var err error
	if tx.store.claimProfiles != nil {
		profile, err = tx.store.claimProfiles.ResolveClaimProfile(ctx, principal)
	} else {
		profile, err = enrolledClaimProfileTx(ctx, tx, chain)
	}
	if err != nil {
		return match.Profile{}, err
	}
	here := false
	for _, ancestor := range chain {
		here = here || ancestor.principal.Capability.Purpose == capability.PurposeHere
	}
	profile = authenticatedClaimProfile(principal.Capability, profile, here)
	return profile, nil
}
