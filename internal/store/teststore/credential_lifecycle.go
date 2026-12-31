package teststore

import (
	"context"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

// RevokeCredential ends the stored credential named by prefix through the
// store's revocation call, at the fixture's clock. The actor is a fixture
// owner's session in the credential's team, or the bootstrap operator for a
// deployment root.
func RevokeCredential(t T, ctx context.Context, st *store.Store, prefix string) {
	t.Helper()
	var team store.Team
	if err := SQL(t, st).QueryRowContext(ctx, rebind(st, `SELECT COALESCE(team,'') FROM capabilities WHERE prefix=?`), prefix).Scan(&team); err != nil {
		t.Fatal(err)
	}
	target := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}
	var err error
	if team == "" {
		operator := operatorAuthorized(t, ctx, st, "")
		err = st.AsOperator().RevokeAuthority(ctx, runstate.Actor{Authority: operator.Principal.Authority}, target)
	} else {
		_, owner := consoleSession(t, ctx, st, team, "fixture-revoker")
		tenant, openErr := st.ForTeam(ctx, team)
		if openErr != nil {
			t.Fatal(openErr)
		}
		err = tenant.RevokeAuthority(ctx, runstate.Actor{Authority: owner.Principal.Authority}, target)
	}
	if err != nil {
		t.Fatal(err)
	}
}
