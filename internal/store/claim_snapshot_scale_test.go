package store_test

import (
	"reflect"
	"strings"
	"testing"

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
}
