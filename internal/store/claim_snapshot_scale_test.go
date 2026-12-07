package store_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresCloudClaimInputsUseOneSnapshot(t *testing.T) {
	storetest.PostgresURL(t)
	var snapshots int
	trace := &store.StatementTrace{BeforeStatement: func(query string) {
		if strings.HasPrefix(strings.ToLower(query), "begin") {
			snapshots++
		}
	}}
	s := tracedPlanStore(t, "controller", trace)
	operator, err := acceptanceBootstrap(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	op := s.AsOperator()
	operatorRef := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: operator.Capability.Prefix}
	launcher, err := op.ProvisionCapability(t.Context(), capability.ProvisionSpec{
		Kind: capability.ProvisionService, Authority: &operatorRef, RegistrationID: "service:snapshot-launcher",
		Subject: capability.Subject{Kind: capability.SubjectService, ID: "snapshot-launcher"},
		Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.ClaimsLaunch}, Metered: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: launcher.Capability.Prefix}
	trace.Enabled.Store(true)
	oldPrincipal, err := op.ResolveAuthority(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	oldProfile, err := op.ReadClaimProfile(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	old := trace.Take()
	if snapshots != 2 {
		t.Fatalf("separate reads opened %d snapshots, want two", snapshots)
	}
	snapshots = 0
	principal, profile, shared, err := op.ReadCloudClaimInputs(t.Context(), ref)
	if err != nil || !shared {
		t.Fatalf("shared input read: supported=%v, error=%v", shared, err)
	}
	if !reflect.DeepEqual(principal, oldPrincipal) || !reflect.DeepEqual(profile, oldProfile) {
		t.Fatal("shared and separate reads returned different inputs")
	}
	got := trace.Take()
	if snapshots != 1 || got.Statements >= old.Statements {
		t.Fatalf("shared read used %d snapshots and %d statements, want one snapshot and fewer than %d statements", snapshots, got.Statements, old.Statements)
	}
	t.Logf("shared read used %d statements, separate reads used %d", got.Statements, old.Statements)
	t.Run("non-cloud authority", func(t *testing.T) {
		if _, _, shared, err := op.ReadCloudClaimInputs(t.Context(), operatorRef); err != nil || shared {
			t.Fatalf("operator preflight supported=%v, err=%v", shared, err)
		}
	})
	t.Run("revoked launcher", func(t *testing.T) {
		actor := runstate.Actor{Kind: runstate.ActorOperator, Authority: operatorRef}
		if err := op.RevokeAuthority(t.Context(), actor, ref); err != nil {
			t.Fatal(err)
		}
		_, _, shared, err := op.ReadCloudClaimInputs(t.Context(), ref)
		var failure *apierr.Error
		if shared || !errors.As(err, &failure) || failure.Code != hosterr.Unauthenticated {
			t.Fatalf("revoked launcher preflight supported=%v, err=%v", shared, err)
		}
	})
}

func TestSQLiteCloudClaimInputsUseLegacyReads(t *testing.T) {
	trace := &store.StatementTrace{}
	s := tracedPlanStore(t, "sqlite", trace)
	trace.Enabled.Store(true)
	if _, _, shared, err := s.AsOperator().ReadCloudClaimInputs(t.Context(), capability.AuthorityRef{}); err != nil || shared {
		t.Fatalf("SQLite preflight supported=%v, err=%v", shared, err)
	}
	if got := trace.Take().Statements; got != 0 {
		t.Fatalf("SQLite issued %d statements before legacy preflight", got)
	}
}
