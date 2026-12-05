package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func authorityStore(t *testing.T) *Store {
	t.Helper()
	return openAuthorityStore(t)
}

func openAuthorityStore(t testing.TB) *Store {
	t.Helper()
	now := time.Now()
	s := &Store{db: rewriteSchemaDB(t), dialect: DialectSQLite, clock: func() time.Time { return now }, runEnvCipher: fixtureSecretCipher(t), auditDigests: fixtureSecretCipher(t)}
	rewriteSchemaExec(t, s.db, "INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1),('b',1,1)")
	return s
}

func authorityRoot(id, team string) capability.Capability {
	return capability.Capability{
		Digest: sha256.Sum256([]byte(id)), Prefix: id, Team: team,
		Subject: capability.Subject{Kind: capability.SubjectMachine, ID: id}, Audience: capability.Controller,
		Grants: []capability.Grant{capability.NodesClaim}, Binding: capability.Binding{Kind: capability.BindingNone},
		Issuance: capability.Delegate, IssuedAt: time.Unix(1, 0).UTC(), ReservedPools: []string{}, Repositories: nil,
	}
}

func TestAuthorityFixtureDoesNotConsumeLifetimeDuringSetup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := authorityStore(t)
		opened := s.now()
		root := authorityRoot("root", "a")
		root.IssuedAt = opened
		expires := opened.Add(time.Hour)
		root.ExpiresAt = &expires
		authorityPersist(t, s, root)
		time.Sleep(2 * time.Hour)
		snapshot, err := s.AsOperator().ReadAuthentication(t.Context(), capability.CredentialLookup{
			Class: capability.CredentialBearer, Audience: capability.Controller, Digest: root.Digest,
		}, capability.RequestEvidence{})
		if err != nil {
			t.Fatalf("fixture setup consumed authority lifetime: %v", err)
		}
		if !snapshot.Now.Equal(opened) {
			t.Fatalf("fixture clocks diverged: snapshot %s, opened %s", snapshot.Now, opened)
		}
	})
}

func authorityPersist(t testing.TB, s *Store, c capability.Capability) {
	t.Helper()
	tx, err := s.beginTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	if err := tx.operator.persistCapabilityTx(t.Context(), tx, c, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorityEnvelopeRefusesProjectionDrift(t *testing.T) {
	s := authorityStore(t)
	authorityPersist(t, s, authorityRoot("root", "a"))
	ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "root"}
	if _, err := s.AsOperator().ResolveAuthority(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, s.db, "UPDATE capabilities SET grants = ? WHERE prefix = 'root'", []byte(`["team.admin"]`))
	if _, err := s.AsOperator().ResolveAuthority(t.Context(), ref); err == nil {
		t.Fatal("accepted index authority wider than envelope")
	}
}

func TestAuthorityResolutionRechecksCrossTeamAncestor(t *testing.T) {
	s := authorityStore(t)
	root := authorityRoot("launcher", "")
	root.Subject.Kind = capability.SubjectService
	root.Grants = []capability.Grant{capability.ClaimsLaunch, capability.OperatorTokens}
	authorityPersist(t, s, root)
	child := authorityRoot("child", "a")
	child.Parent = &capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
	authorityPersist(t, s, child)
	ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: child.Prefix}
	got, err := s.AsOperator().ResolveAuthority(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Capability.Parent == nil || got.Capability.Parent.ID != root.Prefix {
		t.Fatalf("ancestry = %#v", got.Capability.Parent)
	}
	actor := runstate.Actor{Authority: *child.Parent, CapabilityPrefix: root.Prefix}
	if err := s.AsOperator().RevokeAuthority(t.Context(), actor, *child.Parent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AsOperator().ResolveAuthority(t.Context(), ref); err == nil {
		t.Fatal("revoked ancestor stayed live")
	}
}

func authorityMember(t *testing.T, s *Store, id string, role Role, teams ...Team) runstate.Actor {
	t.Helper()
	team := Team("a")
	if len(teams) != 0 {
		team = teams[0]
	}
	s.testOnlyExec(t, "INSERT INTO accounts(id,email,created_at,updated_at) VALUES (?, ?, 1, 1)", id, id+"@example.test")
	s.testOnlyExec(t, "INSERT INTO memberships(team,account_id,role,created_at) VALUES (?,?,?,1)", team, id, role)
	s.testOnlyExec(t, "INSERT INTO sessions(hash,principal,scopes,created_at,expires_at,team,account_id) VALUES (?,?,?,1,?,?,?)", id, id, "runs.read,runs.write,runs.control,team.admin", time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano(), team, id)
	s.testOnlyExec(t, "INSERT INTO session_membership_epochs(session_hash,team,epoch) VALUES (?,?,0)", id, team)
	return runstate.Actor{Authority: capability.AuthorityRef{Kind: capability.AuthoritySession, ID: id}}
}

func TestAuthorityMembershipChangesInvalidateSessionDescendants(t *testing.T) {
	s := authorityStore(t)
	owner := authorityMember(t, s, "owner", RoleOwner)
	member := authorityMember(t, s, "member", RoleEditor)
	child := authorityRoot("child", "a")
	child.Parent = &member.Authority
	child.Grants = []capability.Grant{capability.RunsWrite}
	authorityPersist(t, s, child)
	ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: child.Prefix}
	before, err := s.AsOperator().ResolveAuthority(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(before.Capability.Grants, capability.RunsWrite) {
		t.Fatal("editor descendant lacked run write authority before demotion")
	}
	tenant := &Tenant{s: s, team: "a"}
	role := RoleReader
	if err := tenant.UpdateMembership(t.Context(), owner, MembershipUpdate{AccountID: "member", Role: &role}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AsOperator().ResolveAuthority(t.Context(), ref); err == nil {
		t.Fatal("demoted member retained descendant authority")
	}
	if err := tenant.UpdateMembership(t.Context(), owner, MembershipUpdate{AccountID: "owner", Role: &role}); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("last owner demotion: %v", err)
	}
	if err := tenant.UpdateMembership(t.Context(), owner, MembershipUpdate{AccountID: "member"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AsOperator().ResolveAuthority(t.Context(), ref); err == nil {
		t.Fatal("removed member descendant stayed live")
	}
}

func TestAuthorityMissingCycleExpiryAndForgedFenceFailClosed(t *testing.T) {
	for _, problem := range []string{"missing", "cycle", "expiry"} {
		t.Run(problem, func(t *testing.T) {
			s := authorityStore(t)
			c := authorityRoot("root", "a")
			if problem == "missing" {
				c.Parent = &capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "gone"}
			}
			if problem == "cycle" {
				c.Parent = &capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "root"}
			}
			if problem == "expiry" {
				expiry := time.Unix(2, 0).UTC()
				c.ExpiresAt = &expiry
			}
			authorityPersist(t, s, c)
			if _, err := s.AsOperator().ResolveAuthority(t.Context(), capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "root"}); err == nil {
				t.Fatal("accepted invalid authority")
			}
		})
	}
	s := authorityStore(t)
	actor := authorityMember(t, s, "owner", RoleOwner)
	actor.CapabilityPrefix = "forged"
	err := (&Tenant{s: s, team: "a"}).RevokeAuthority(context.Background(), actor, actor.Authority)
	var refusal *apierr.Error
	if !errors.As(err, &refusal) || refusal.Code != hosterr.Forbidden {
		t.Fatalf("forged fence: %v", err)
	}
}

func authorityClaimFixture(t *testing.T, s *Store, root capability.Capability) capability.AwardSpec {
	t.Helper()
	authorityPersist(t, s, root)
	future := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	rewriteSchemaExec(t, s.db, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days) VALUES ('a','run',1,'ci','running',?,'sealed',1,'gh:1','host','execute','account',1,'r30',30)`, []byte(`{"version":1,"request":{"git":{"repository":{"key":"gh:1"}}},"provenance":{"trust":"asserted","pipeline":"ci","writer":"account/fixture"}}`))
	rewriteSchemaExec(t, s.db, `INSERT INTO triggers(team,id,unit_kind,available_at,created_at,expires_at,needs_labels,prefers_labels) VALUES ('a','run','trigger',1,1,?,?,?)`, future, []byte(`[]`), []byte(`[]`))
	rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,generation,attempt,spec_json,execution_json) VALUES ('a','run','job','pending',6,2,?,?)`, []byte(`{}`), []byte(`{}`))
	unit, err := encodeAwardUnit(UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job"})
	if err != nil {
		t.Fatal(err)
	}
	return capability.AwardSpec{Claimant: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}, Unit: capability.UnitNode, UnitID: unit, Purpose: capability.PurposeWork, Delivery: capability.DeliveryDirect}
}

func TestAuthorityAwardDerivesBindingAndBilling(t *testing.T) {
	s := authorityStore(t)
	root := authorityRoot("machine", "a")
	root.ReservedPools = []string{"prod"}
	spec := authorityClaimFixture(t, s, root)
	tx, err := s.beginTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	issued, err := issueFixtureAward(t, s, tx, spec)
	if err != nil {
		t.Fatal(err)
	}
	c := issued.Capability
	if c.Team != "a" || c.Binding.RunID != "run" || c.Binding.NodeID != "job" || c.Binding.Generation != 7 || c.Binding.Attempt != 0 || c.Binding.Holder != "machine" || len(c.ReservedPools) != 1 || c.Billing == nil || c.Billing.Unit != capability.BillingJob {
		t.Fatalf("award = %#v", c)
	}
	if c.Digest != sha256.Sum256([]byte(issued.Raw)) {
		t.Fatal("bearer digest differs")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rewriteSchemaCount(t, s.db, "billing_awards", 1)
	if _, err := s.AsOperator().ResolveAuthority(t.Context(), capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: c.Prefix}); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorityBootstrapExchangeIsAtomicAndSingleUse(t *testing.T) {
	s, bootstrap := adapterBootstrap(t)
	tx, err := s.beginTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	exchanged, err := s.issue(t.Context(), tx, capability.IssueRequest{Kind: capability.Exchange, Exchange: &capability.ExchangeSpec{BootstrapPrefix: bootstrap.Capability.Prefix}})
	if err != nil {
		t.Fatal(err)
	}
	if exchanged.Capability.Parent.ID != "launcher" || exchanged.Capability.Billing.ReservationID != bootstrap.Capability.Billing.ReservationID {
		t.Fatal("exchange detached ancestry or billing")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx, err = s.beginTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	if _, err := s.issue(t.Context(), tx, capability.IssueRequest{Kind: capability.Exchange, Exchange: &capability.ExchangeSpec{BootstrapPrefix: bootstrap.Capability.Prefix}}); err == nil {
		t.Fatal("bootstrap exchanged twice")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	rewriteSchemaCount(t, s.db, "billing_awards", 1)
	if _, err := s.AsOperator().ResolveAuthority(t.Context(), capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: exchanged.Capability.Prefix}); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorityAwardRefusesForeignStaleAndUnreservedMeteredClaims(t *testing.T) {
	for _, kind := range []string{"foreign", "stale", "metered"} {
		t.Run(kind, func(t *testing.T) {
			s := authorityStore(t)
			root := authorityRoot("machine", "a")
			if kind == "foreign" {
				root.Team = "b"
			}
			if kind == "metered" {
				root.RootMetered = true
			}
			spec := authorityClaimFixture(t, s, root)
			if kind == "stale" {
				rewriteSchemaExec(t, s.db, "UPDATE nodes SET generation = 7 WHERE run_id = 'run'")
			}
			tx, err := s.beginTx(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer rollbackOrLog(tx)
			if _, err := issueFixtureAward(t, s, tx, spec); err == nil {
				t.Fatal("invalid award accepted")
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			rewriteSchemaCount(t, s.db, "capabilities", 1)
			rewriteSchemaCount(t, s.db, "billing_awards", 0)
		})
	}
}

func TestRemoteCacheReadsNeedTheRoleThatRunsCode(t *testing.T) {
	for role, allowed := range map[Role]bool{RoleReader: false, RoleEditor: true, RoleOwner: true} {
		t.Run(string(role), func(t *testing.T) {
			s := authorityStore(t)
			member := authorityMember(t, s, "member", role)
			child := authorityRoot("remote-cache", "a")
			child.Subject = capability.Subject{Kind: capability.SubjectAccount, ID: "member"}
			child.Parent = &member.Authority
			child.Grants = []capability.Grant{capability.DataRead}
			child.Repositories = []string{"gh:1"}
			child.Data = &capability.DataScope{Use: capability.DataRemoteCache, RepositoryKey: "gh:1", ReadRefs: []string{"main"}, VerifiedDefaultOnly: true}
			authorityPersist(t, s, child)
			p, err := s.AsOperator().ResolveAuthority(t.Context(), capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: child.Prefix})
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(p.Capability.Grants, capability.DataRead) != allowed {
				t.Fatalf("%s remote cache read grant = %v", role, p.Capability.Grants)
			}
		})
	}
}

func issueFixtureAward(t *testing.T, s *Store, tx *storeTx, spec capability.AwardSpec) (capability.Issued, error) {
	t.Helper()
	unit, err := decodeAwardUnit(spec.Unit, spec.UnitID)
	if err != nil {
		return capability.Issued{}, err
	}
	expiry := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	prospective := &awardRow{team: "a", run: string(unit.RunID), node: string(unit.NodeID), generation: 7, holder: "machine", lease: sql.NullInt64{Int64: expiry, Valid: true}}
	issued, err := s.issueTx(t.Context(), tx, capability.IssueRequest{Kind: capability.Award, Award: &spec}, prospective)
	if err != nil {
		return capability.Issued{}, err
	}
	if spec.Unit == capability.UnitNode {
		_, err = tx.execContext(t.Context(), `UPDATE nodes SET status='running',claimed_by='machine',capability_prefix=?,lease_expires_at=?,generation=7,attempt=2,started_at=1 WHERE run_id=? AND node_id=?`, issued.Capability.Prefix, expiry, unit.RunID, unit.NodeID)
	} else {
		err = writeOwnerClaimTx(t.Context(), tx, UnitClaim{Team: "a", Kind: unit.Kind, RunID: string(unit.RunID), NodeID: string(unit.NodeID), SourceGeneration: unit.SourceGeneration, Award: runstate.ClaimAward{Holder: "machine", CapabilityPrefix: issued.Capability.Prefix, Generation: 7, LeaseExpiresAt: time.Unix(0, expiry)}})
	}
	return issued, err
}

func TestAuthorityCloudAwardDurationRefusalNamesLimitUsageAndRemedy(t *testing.T) {
	s := authorityStore(t)
	root := authorityRoot("machine", "")
	root.Subject.Kind = capability.SubjectService
	root.Grants = []capability.Grant{capability.ClaimsLaunch}
	spec := authorityClaimFixture(t, s, root)
	began := s.now().Add(-4*time.Hour - 10*time.Minute)
	rewriteSchemaExec(t, s.db, `INSERT INTO billing_awards(team,reservation_id,capability_prefix,run_id,node_id,generation,payer_team,metered,executor_class,billing_start,unit_kind,billing_unit,awarded_at) VALUES ('a','prior-award','prior-cloud','run','job',1,'a',1,'cloud','at_start','node','job',?)`, began.UnixNano())
	tx, err := s.beginTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	_, err = issueFixtureAward(t, s, tx, spec)
	var refusal *apierr.Error
	if !errors.As(err, &refusal) || refusal.Code != apierr.BadRequest {
		t.Fatalf("over-duration Cloud award: %v", err)
	}
	for _, want := range []string{"New standing job duration limit is 4h0m0s", "current elapsed time is 4h10m0s", "higher standing", "support@sparkwing.dev"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("duration refusal %q omits %q", err, want)
		}
	}
}
