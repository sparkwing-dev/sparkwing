package store_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type narrowingFixture struct {
	target       *storetest.Target
	st           *store.Store
	tn           *store.Tenant
	owner        runstate.Actor
	settings     capability.Authorized
	memberID     string
	deletion     capability.Authorized
	session      capability.AuthorityRef
	machine      capability.AuthorityRef
	delegate     capability.AuthorityRef
	token        capability.AuthorityRef
	sessionRaw   string
	rotation     capability.Authorized
	tokenExpires time.Time
}

func newNarrowingFixture(t *testing.T) narrowingFixture {
	t.Helper()
	ctx := t.Context()
	f := narrowingFixture{target: storetest.NewPostgres(t)}
	f.st = f.target.Open(t)
	owner := signIn(t, f.st, "owner", "owner@example.com")
	f.tn = tenant(t, f.st, owner.PersonalTeam)
	member := signIn(t, f.st, "member", "member@example.com")
	f.memberID = member.Account.ID
	if _, err := f.st.DB().ExecContext(ctx, `INSERT INTO memberships(team,account_id,role,created_at) VALUES ($1,$2,'editor',1)`, f.tn.Team(), f.memberID); err != nil {
		t.Fatal(err)
	}
	ownerRaw := accountSession(t, f.st, owner.Account.ID, f.tn.Team())
	f.owner = runstate.Actor{Kind: runstate.ActorOperator, Authority: sessionRef(ownerRaw)}
	f.settings = routeAuthority(t, f.st, ownerRaw, "PUT", "/api/v1/team/settings", capability.Target{Team: string(f.tn.Team())})
	allow := true
	if err := f.tn.SetAuthorizedTeamSettings(ctx, f.settings, store.TeamSettingsUpdate{MembersCanAddMachines: &allow}); err != nil {
		t.Fatal(err)
	}
	f.sessionRaw = accountSession(t, f.st, f.memberID, f.tn.Team())
	f.session = sessionRef(f.sessionRaw)
	machine, err := f.st.AsOperator().ProvisionCapability(ctx, capability.ProvisionSpec{
		Kind: capability.ProvisionMachine, Personal: true, Authority: &f.session, Team: string(f.tn.Team()),
		RegistrationID: "runner:" + string(f.tn.Team()) + ":mine", Subject: capability.Subject{Kind: capability.SubjectMachine, ID: "mine"},
		Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.NodesClaim},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.machine = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: machine.Capability.Prefix}
	delegate, err := f.st.AsOperator().DelegateCapability(ctx, capability.DelegateSpec{Parent: f.machine, Audience: capability.Controller, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.NodesClaim}})
	if err != nil {
		t.Fatal(err)
	}
	f.delegate = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: delegate.Capability.Prefix}
	f.token, f.tokenExpires = memberToken(t, f, f.session)
	f.rotation = routeAuthority(t, f.st, f.sessionRaw, "POST", "/api/v1/tokens/{token}/rotate", capability.Target{Team: string(f.tn.Team()), TokenPrefix: f.machine.ID})
	f.deletion = storetest.AccountAuthority(t, f.st, f.memberID)
	for _, ref := range []capability.AuthorityRef{f.delegate, f.token} {
		if err := f.st.ResolveLockedAuthorityForTest(ctx, ref); err != nil {
			t.Fatalf("fixture authority %s does not resolve: %v", ref.ID, err)
		}
	}
	return f
}

func memberToken(t *testing.T, f narrowingFixture, session capability.AuthorityRef) (capability.AuthorityRef, time.Time) {
	t.Helper()
	token, err := f.st.AsOperator().ProvisionCapability(t.Context(), capability.ProvisionSpec{
		Kind: capability.ProvisionMember, AllowTeamAdmin: true, Authority: &session, Team: string(f.tn.Team()),
		Subject: capability.Subject{Kind: capability.SubjectAccount, ID: f.memberID}, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.RunsRead},
	})
	if err != nil {
		t.Fatal(err)
	}
	return capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: token.Capability.Prefix}, *token.Capability.ExpiresAt
}

func accountSession(t *testing.T, st *store.Store, account string, team store.Team) string {
	t.Helper()
	raw, _, _, err := st.AsOperator().CreateAccountSession(t.Context(), store.Account{ID: account}, team, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func sessionRef(raw string) capability.AuthorityRef {
	digest := sha256.Sum256([]byte(raw))
	return capability.AuthorityRef{Kind: capability.AuthoritySession, ID: hex.EncodeToString(digest[:])}
}

func routeAuthority(t *testing.T, st *store.Store, raw, method, path string, target capability.Target) capability.Authorized {
	t.Helper()
	route, ok := capability.LookupRoute(method, path)
	if !ok {
		t.Fatalf("no route %s %s", method, path)
	}
	auth, err := capability.NewAuthenticator(st.AsOperator()).Authenticate(t.Context(), capability.Presentation{Class: capability.CredentialSession, Raw: raw}, route)
	if err != nil {
		t.Fatal(err)
	}
	a, err := capability.Authorize(t.Context(), st.AsOperator(), route, auth, target)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func narrowings() []struct {
	name   string
	ref    func(narrowingFixture) capability.AuthorityRef
	narrow func(context.Context, narrowingFixture) error
} {
	delegate := func(f narrowingFixture) capability.AuthorityRef { return f.delegate }
	return []struct {
		name   string
		ref    func(narrowingFixture) capability.AuthorityRef
		narrow func(context.Context, narrowingFixture) error
	}{
		{"leaf revoke", delegate, func(ctx context.Context, f narrowingFixture) error {
			return f.tn.RevokeAuthority(ctx, f.owner, f.delegate)
		}},
		{"ancestor revoke", delegate, func(ctx context.Context, f narrowingFixture) error {
			return f.tn.RevokeAuthority(ctx, f.owner, f.machine)
		}},
		{"membership removal", delegate, func(ctx context.Context, f narrowingFixture) error {
			return f.tn.UpdateMembership(ctx, f.owner, store.MembershipUpdate{AccountID: f.memberID})
		}},
		{"demotion below the requirement's grant", delegate, func(ctx context.Context, f narrowingFixture) error {
			return f.tn.UpdateMembership(ctx, f.owner, store.MembershipUpdate{AccountID: f.memberID, Role: rolePointer(store.RoleReader)})
		}},
		{"member machines turned off", delegate, func(ctx context.Context, f narrowingFixture) error {
			allow := false
			return f.tn.SetAuthorizedTeamSettings(ctx, f.settings, store.TeamSettingsUpdate{MembersCanAddMachines: &allow})
		}},
		{"session revoke", func(f narrowingFixture) capability.AuthorityRef { return f.token }, func(ctx context.Context, f narrowingFixture) error {
			return f.tn.RevokeAuthority(ctx, f.owner, f.session)
		}},
		{"logout", func(f narrowingFixture) capability.AuthorityRef { return f.token }, func(ctx context.Context, f narrowingFixture) error {
			_, err := f.st.AsOperator().DeleteSession(f.sessionRaw) //nolint:contextcheck // DeleteSession has no caller-context variant.
			return err
		}},
		{"ancestor rotation without grace", delegate, func(ctx context.Context, f narrowingFixture) error {
			_, err := f.tn.RotateCapability(ctx, f.rotation, 0, nil)
			return err
		}},
		{"account deletion", delegate, func(ctx context.Context, f narrowingFixture) error {
			a := f.deletion
			preview, err := f.st.AsOperator().PreviewAccountDeletion(ctx, a)
			if err != nil {
				return err
			}
			var teams []string
			for _, team := range preview.Teams {
				teams = append(teams, string(team))
			}
			_, err = f.st.AsOperator().DeleteOwnAccount(ctx, a, f.memberID, teams)
			return err
		}},
		{"team deletion", delegate, func(ctx context.Context, f narrowingFixture) error {
			_, _, err := f.st.AsOperator().RequestTeamDeletion(ctx, f.tn.Team())
			return err
		}},
	}
}

func requireAuthorityRefused(t *testing.T, err error) {
	t.Helper()
	var failure *apierr.Error
	if !errors.As(err, &failure) || failure.Code != hosterr.Unauthenticated {
		t.Fatalf("resolution after the narrowing committed: %v, want an unauthenticated refusal", err)
	}
}

func isRowLock(query string) bool {
	for _, suffix := range []string{" FOR UPDATE", " FOR SHARE", " FOR NO KEY UPDATE"} {
		if strings.HasSuffix(query, suffix) {
			return true
		}
	}
	return false
}

// A narrowing that commits after discovery but before the locks is seen by
// the verification read taken under those locks.
func TestPostgresNarrowingCommittedDuringDiscoveryIsRefused(t *testing.T) {
	for _, tc := range narrowings() {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			t.Cleanup(cancel)
			f := newNarrowingFixture(t)
			paused, resume := make(chan struct{}), make(chan struct{})
			var armed atomic.Bool
			reader := store.OpenQueryHookPostgresForTest(t, f.target.DSN(), func(query string) {
				if isRowLock(query) && armed.CompareAndSwap(true, false) {
					close(paused)
					<-resume
				}
			})
			armed.Store(true)
			done := make(chan error, 1)
			go func() { done <- reader.ResolveLockedAuthorityForTest(ctx, tc.ref(f)) }()
			select {
			case <-paused:
			case err := <-done:
				t.Fatalf("resolution finished without taking a row lock: %v", err)
			}
			if err := tc.narrow(ctx, f); err != nil {
				t.Fatalf("narrowing: %v", err)
			}
			close(resume)
			requireAuthorityRefused(t, <-done)
		})
	}
}

func countingReader(t *testing.T, dsn string) (*store.Store, *atomic.Bool, *atomic.Int64) {
	t.Helper()
	armed, reads := new(atomic.Bool), new(atomic.Int64)
	reader := store.OpenQueryHookPostgresForTest(t, dsn, func(query string) {
		// hack: Count envelope reads themselves, including the same read when it supplies a post-lock clock.
		query = strings.TrimPrefix(query, "WITH clock_row AS MATERIALIZED (")
		if armed.Load() && strings.HasPrefix(query, "SELECT digest,authority_json,") {
			reads.Add(1)
		}
	})
	return reader, armed, reads
}

// A writer keeps its verified authority across an authority-free write only because it still holds the rows every
// narrowing must lock: the narrowing waits for the writer's commit, so neither resolution sees it, and the second
// resolution reads less than the first.
func TestPostgresNarrowingWaitsForAWriterKeepingItsAuthority(t *testing.T) {
	for _, tc := range narrowings() {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			t.Cleanup(cancel)
			f := newNarrowingFixture(t)
			reader, armed, reads := countingReader(t, f.target.DSN())
			pids, release, writer := make(chan int, 1), make(chan struct{}), make(chan error, 1)
			var first int64
			armed.Store(true)
			go func() {
				writer <- reader.HoldKeptAuthorityForTest(ctx, tc.ref(f), `UPDATE nodes SET last_heartbeat=last_heartbeat WHERE team='none'`, func(pid int) {
					first = reads.Swap(0)
					pids <- pid
					<-release
				})
			}()
			var pid int
			select {
			case pid = <-pids:
			case err := <-writer:
				t.Fatalf("writer did not resolve: %v", err)
			}
			b := &runBlocker{t: t, ctx: ctx, db: f.st.DB(), pid: pid, done: make(chan error, 1)}
			b.start(func() error { return tc.narrow(ctx, f) })
			b.waitBlocked(1)
			close(release)
			if err := <-writer; err != nil {
				t.Fatalf("writer's resolution after its own write: %v", err)
			}
			// safety: the first resolution walks the chain twice; the second walks once, reading every node but the kept,
			// requirement-free delegate. Forgetting it would add one read; the token's chain keeps no node.
			want := first / 2
			if tc.ref(f) == f.delegate {
				want--
			}
			if second := reads.Load(); second != want {
				t.Fatalf("the resolution after the authority-free write read %d credentials (first read %d), want %d", second, first, want)
			}
			if err := <-b.done; err != nil {
				t.Fatalf("narrowing after the writer committed: %v", err)
			}
			requireAuthorityRefused(t, f.st.ResolveLockedAuthorityForTest(ctx, tc.ref(f)))
		})
	}
}

// A narrowing that holds its locks makes a writer wait on them; once it commits, the woken writer's locked read
// sees it.
func TestPostgresNarrowingCommittedWhileTheWriterWaitsIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ref    func(narrowingFixture) capability.AuthorityRef
		target func(narrowingFixture) capability.AuthorityRef
	}{
		{"leaf revoke", func(f narrowingFixture) capability.AuthorityRef { return f.delegate }, func(f narrowingFixture) capability.AuthorityRef { return f.delegate }},
		{"ancestor revoke", func(f narrowingFixture) capability.AuthorityRef { return f.delegate }, func(f narrowingFixture) capability.AuthorityRef { return f.machine }},
		{"session revoke", func(f narrowingFixture) capability.AuthorityRef { return f.token }, func(f narrowingFixture) capability.AuthorityRef { return f.session }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			t.Cleanup(cancel)
			f := newNarrowingFixture(t)
			pids, release, narrowing := make(chan int, 1), make(chan struct{}), make(chan error, 1)
			go func() {
				narrowing <- f.tn.HoldRevocationForTest(ctx, f.owner, tc.target(f), func(pid int) {
					pids <- pid
					<-release
				})
			}()
			var pid int
			select {
			case pid = <-pids:
			case err := <-narrowing:
				t.Fatalf("narrowing did not reach its commit: %v", err)
			}
			b := &runBlocker{t: t, ctx: ctx, db: f.st.DB(), pid: pid, done: make(chan error, 1)}
			b.start(func() error { return f.st.ResolveLockedAuthorityForTest(ctx, tc.ref(f)) })
			b.waitBlocked(1)
			close(release)
			if err := <-narrowing; err != nil {
				t.Fatalf("narrowing: %v", err)
			}
			requireAuthorityRefused(t, <-b.done)
		})
	}
}

// Membership and session membership epochs are read without a lock this transaction holds, so a change another
// transaction commits between two checks must refuse the second, as a fresh read would.
func TestPostgresUncoveredEpochChangeIsSeenByTheWritersNextCheck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, narrowingFixture) capability.AuthorityRef
		write string
		args  func(narrowingFixture) []any
	}{
		{
			"session membership epoch rewritten", func(_ *testing.T, f narrowingFixture) capability.AuthorityRef { return f.token },
			`UPDATE session_membership_epochs SET epoch=epoch+7 WHERE session_hash=$1`, sessionEpochKey,
		},
		{
			"session membership epoch deleted", func(_ *testing.T, f narrowingFixture) capability.AuthorityRef { return f.token },
			`DELETE FROM session_membership_epochs WHERE session_hash=$1`, sessionEpochKey,
		},
		{"membership epoch bumped", func(t *testing.T, f narrowingFixture) capability.AuthorityRef {
			if _, err := f.st.DB().ExecContext(t.Context(), `INSERT INTO membership_epochs(team,account_id,epoch) VALUES ($1,$2,1)`, f.tn.Team(), f.memberID); err != nil {
				t.Fatal(err)
			}
			token, _ := memberToken(t, f, sessionRef(accountSession(t, f.st, f.memberID, f.tn.Team())))
			return token
		}, `UPDATE membership_epochs SET epoch=epoch+1 WHERE team=$1 AND account_id=$2`, func(f narrowingFixture) []any { return []any{f.tn.Team(), f.memberID} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			t.Cleanup(cancel)
			f := newNarrowingFixture(t)
			ref := tc.setup(t, f)
			err := f.st.HoldKeptAuthorityForTest(ctx, ref, `UPDATE nodes SET last_heartbeat=last_heartbeat WHERE team='none'`, func(int) {
				wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
				defer wcancel()
				result, err := f.st.DB().ExecContext(wctx, tc.write, tc.args(f)...)
				if err != nil {
					t.Fatalf("uncovered epoch change: %v", err)
				}
				if rows, _ := result.RowsAffected(); rows == 0 {
					t.Fatal("uncovered epoch change touched no row")
				}
			})
			requireAuthorityRefused(t, err)
		})
	}
}

func sessionEpochKey(f narrowingFixture) []any { return []any{f.session.ID} }

// A chain with no requirement holds every fact it reads under its locks, so a second check after an authority-free
// write reads nothing while a revocation of its root waits on those locks.
func TestPostgresCoveredAuthorityIsReusedWhileARevocationWaits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	target := storetest.NewPostgres(t)
	st := target.Open(t)
	root, leaf, revoke := serviceChain(t, st, nil)
	reader, armed, reads := countingReader(t, target.DSN())
	pids, release, writer := make(chan int, 1), make(chan struct{}), make(chan error, 1)
	armed.Store(true)
	go func() {
		writer <- reader.HoldKeptAuthorityForTest(ctx, leaf, `INSERT INTO concurrency_entries(team,key,capacity,updated_at) VALUES ('default','authority-memo-probe',1,1)`, func(pid int) {
			reads.Store(0)
			pids <- pid
			<-release
		})
	}()
	var pid int
	select {
	case pid = <-pids:
	case err := <-writer:
		t.Fatalf("writer did not resolve: %v", err)
	}
	b := &runBlocker{t: t, ctx: ctx, db: st.DB(), pid: pid, done: make(chan error, 1)}
	b.start(func() error { return revoke(ctx, root) })
	b.waitBlocked(1)
	close(release)
	if err := <-writer; err != nil {
		t.Fatalf("writer's resolution after its own write: %v", err)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("the resolution after an authority-free write read %d credentials, want every covered fact reused", n)
	}
	if err := <-b.done; err != nil {
		t.Fatalf("revocation after the writer committed: %v", err)
	}
	requireAuthorityRefused(t, st.ResolveLockedAuthorityForTest(ctx, leaf))
}

// A resolution whose whole lock set the transaction already holds reads each credential once, under those locks.
func TestPostgresResolutionUnderHeldLocksReadsEachCredentialOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	target := storetest.NewPostgres(t)
	st := target.Open(t)
	_, leaf, _ := serviceChain(t, st, nil)
	reader, armed, reads := countingReader(t, target.DSN())
	if err := reader.LockThenResolveForTest(ctx, leaf, func() { armed.Store(true) }); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 2 {
		t.Fatalf("resolution under held locks read %d credentials, want each of the 2 once", n)
	}
}

// A reused chain is still judged against the clock on every use: the delegate's check is kept across the write, so
// its expiry, crossed between the two checks, must refuse the second one. The store clock is injected, because the
// PostgreSQL database clock cannot be moved past an expiry without waiting.
func TestPostgresKeptAuthorityExpiresAtTheStoreClock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	target := storetest.NewPostgres(t)
	st := target.Open(t)
	expires := time.Now().UTC().Add(time.Hour)
	_, leaf, _ := serviceChain(t, st, &expires)
	reader, armed, reads := countingReader(t, target.DSN())
	now := time.Now().UTC()
	reader.SetTestClock(t, func() time.Time { return now })
	err := reader.HoldKeptAuthorityForTest(ctx, leaf, `UPDATE nodes SET last_heartbeat=last_heartbeat WHERE team='none'`, func(int) {
		now = expires
		armed.Store(true)
	})
	if n := reads.Load(); n != 0 {
		t.Fatalf("the check after the write read %d credentials, want the delegate's check reused", n)
	}
	requireAuthorityRefused(t, err)
}

// safety: neither node carries a membership requirement, so its locks cover every fact the chain reads.
func serviceChain(t *testing.T, st *store.Store, leafExpires *time.Time) (root, leaf capability.AuthorityRef, revoke func(context.Context, capability.AuthorityRef) error) {
	t.Helper()
	ctx := t.Context()
	operator, err := acceptanceBootstrap(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	operatorRef := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: operator.Capability.Prefix}
	service, err := st.AsOperator().ProvisionCapability(ctx, capability.ProvisionSpec{
		Kind: capability.ProvisionService, Authority: &operatorRef, RegistrationID: "service:authority-memo", Subject: capability.Subject{Kind: capability.SubjectService, ID: "authority-memo"},
		Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.ClaimsLaunch},
	})
	if err != nil {
		t.Fatal(err)
	}
	root = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: service.Capability.Prefix}
	delegate, err := st.AsOperator().DelegateCapability(ctx, capability.DelegateSpec{Parent: root, Audience: capability.Controller, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.ClaimsLaunch}, ExpiresAt: leafExpires})
	if err != nil {
		t.Fatal(err)
	}
	leaf = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: delegate.Capability.Prefix}
	actor := runstate.Actor{Authority: operatorRef, CapabilityPrefix: operatorRef.ID}
	return root, leaf, func(ctx context.Context, target capability.AuthorityRef) error {
		return st.AsOperator().RevokeAuthority(ctx, actor, target)
	}
}

// A writer that resolved its authority holds the rows every narrowing must
// lock, so the narrowing waits for the writer to commit.
func TestPostgresNarrowingWaitsForResolvedWriter(t *testing.T) {
	for _, tc := range narrowings() {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			t.Cleanup(cancel)
			f := newNarrowingFixture(t)
			pids, release, writer := make(chan int, 1), make(chan struct{}), make(chan error, 1)
			go func() {
				writer <- f.st.HoldResolvedAuthorityForTest(ctx, tc.ref(f), func(pid int) {
					pids <- pid
					<-release
				})
			}()
			var pid int
			select {
			case pid = <-pids:
			case err := <-writer:
				t.Fatalf("writer did not resolve: %v", err)
			}
			b := &runBlocker{t: t, ctx: ctx, db: f.st.DB(), pid: pid, done: make(chan error, 1)}
			b.start(func() error { return tc.narrow(ctx, f) })
			b.waitBlocked(1)
			close(release)
			if err := <-writer; err != nil {
				t.Fatalf("writer: %v", err)
			}
			if err := <-b.done; err != nil {
				t.Fatalf("narrowing after the writer committed: %v", err)
			}
			requireAuthorityRefused(t, f.st.ResolveLockedAuthorityForTest(ctx, tc.ref(f)))
		})
	}
}

// A row first found absent and then locked inside a savepoint is released when the transaction rolls back to it, so
// the lock list must not report it held (the single-walk check asks exactly that), another transaction can lock the
// row at once, and resolving the chain that needs it is refused rather than verified over an unlocked read.
func TestPostgresRollbackDropsALockTakenOnAOnceAbsentRow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	f := newNarrowingFixture(t)
	db := f.st.DB()
	if _, err := db.ExecContext(ctx, `DELETE FROM memberships WHERE team=$1 AND account_id=$2`, f.tn.Team(), f.memberID); err != nil {
		t.Fatal(err)
	}
	var lockable error
	held, err := f.st.AbsentMembershipRollbackForTest(ctx, string(f.tn.Team()), f.memberID, f.token, func() {
		if _, err := db.ExecContext(ctx, `INSERT INTO memberships(team,account_id,role,created_at) VALUES ($1,$2,'editor',1)`, f.tn.Team(), f.memberID); err != nil {
			t.Fatal(err)
		}
	}, func() {
		_, lockable = db.ExecContext(ctx, `SELECT account_id FROM memberships WHERE team=$1 AND account_id=$2 FOR UPDATE NOWAIT`, f.tn.Team(), f.memberID)
	})
	if held {
		t.Fatal("after rolling back to the savepoint the membership lock taken inside it still counts as held")
	}
	if lockable != nil {
		t.Fatalf("another transaction could not lock the membership row after the rollback: %v", lockable)
	}
	if err == nil {
		t.Fatal("the chain resolved by the single walk although its membership row was no longer locked")
	}
	t.Logf("resolution after the rollback: %v", err)
}

// Asking again for a row first found absent is a new acquisition, so it is refused once a lock later in the order is
// held, as any out-of-order acquisition is, whether through the lock set or the financial team lock.
func TestPostgresOnceAbsentRowKeepsTheLockOrder(t *testing.T) {
	for _, tc := range []struct {
		name      string
		laterTeam store.Team
		financial bool
	}{
		{"lock set after an authority row", "", false},
		{"financial team lock after a later team", "zz-later", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			t.Cleanup(cancel)
			f := newNarrowingFixture(t)
			db := f.st.DB()
			if tc.laterTeam != "" {
				if _, err := db.ExecContext(ctx, `INSERT INTO teams(name,created_at,updated_at) VALUES ($1,1,1)`, tc.laterTeam); err != nil {
					t.Fatal(err)
				}
			}
			err := f.st.AbsentTeamThenLaterLockForTest(ctx, "ghost-team", f.machine, tc.laterTeam, tc.financial, func() {
				if _, err := db.ExecContext(ctx, `INSERT INTO teams(name,created_at,updated_at) VALUES ('ghost-team',1,1)`); err != nil {
					t.Fatal(err)
				}
			})
			if err == nil || !strings.Contains(err.Error(), "order") && !strings.Contains(err.Error(), "incomplete authority lock set") {
				t.Fatalf("a once-absent row locked after a later lock: %v, want a lock-order refusal", err)
			}
		})
	}
}

// The lock list must agree with PostgreSQL at every step of a once-absent row's life: a re-request after a later lock
// is refused like any out-of-order request, a share lock is recorded as share so a write request is not skipped, and
// a lock taken inside a savepoint is gone from the list once the transaction rolls back to it.
func TestPostgresLockListMatchesTheLocksHeldForAOnceAbsentRow(t *testing.T) {
	type want struct {
		refused, held, heldForWrite bool
		update, share               string
	}
	for _, tc := range []struct {
		name  string
		later bool
		want  map[string]want
	}{
		{"no later lock", false, map[string]want{
			"optional write lock":          {held: false, update: "no row", share: "no row"},
			"share request in savepoint":   {held: true, update: "blocked", share: "free"},
			"write request in savepoint":   {refused: true, held: true, update: "blocked", share: "free"},
			"after rollback":               {update: "free", share: "free"},
			"write request after rollback": {held: true, heldForWrite: true, update: "blocked", share: "blocked"},
		}},
		{"after a later authority lock", true, map[string]want{
			"optional write lock":          {update: "no row", share: "no row"},
			"later authority lock":         {update: "no row", share: "no row"},
			"share request in savepoint":   {refused: true, update: "free", share: "free"},
			"write request in savepoint":   {refused: true, update: "free", share: "free"},
			"after rollback":               {update: "free", share: "free"},
			"write request after rollback": {refused: true, update: "free", share: "free"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			t.Cleanup(cancel)
			target := storetest.NewPostgres(t)
			st := target.Open(t)
			root, _, _ := serviceChain(t, st, nil)
			db := st.DB()
			var team string
			if err := db.QueryRowContext(ctx, `SELECT name FROM teams ORDER BY name LIMIT 1`).Scan(&team); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO accounts(id,email,created_at,updated_at) VALUES ('ghost','ghost@example.test',1,1)`); err != nil {
				t.Fatal(err)
			}
			other := func(mode string) string {
				probe, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = probe.Rollback() }()
				if _, err := probe.ExecContext(ctx, `SET LOCAL lock_timeout='300ms'`); err != nil {
					t.Fatal(err)
				}
				var id string
				switch err := probe.QueryRowContext(ctx, `SELECT account_id FROM memberships WHERE team=$1 AND account_id='ghost' `+mode, team).Scan(&id); {
				case err == nil:
					return "free"
				case errors.Is(err, sql.ErrNoRows):
					return "no row"
				default:
					return "blocked"
				}
			}
			var later *capability.AuthorityRef
			if tc.later {
				later = &root
			}
			seen := 0
			err := st.AbsentRowSequenceForTest(ctx, team, "ghost", later, func() {
				if _, err := db.ExecContext(ctx, `INSERT INTO memberships(team,account_id,role,created_at) VALUES ($1,'ghost','editor',1)`, team); err != nil {
					t.Fatal(err)
				}
			}, func(stage string, err error, held, heldForWrite bool) {
				w, ok := tc.want[stage]
				if !ok {
					t.Fatalf("unexpected stage %q", stage)
				}
				seen++
				got := want{refused: err != nil, held: held, heldForWrite: heldForWrite, update: other("FOR UPDATE"), share: other("FOR SHARE")}
				if got != w {
					t.Errorf("%s: list and PostgreSQL report %+v (err %v), want %+v", stage, got, err, w)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if seen != len(tc.want) {
				t.Fatalf("checked %d stages, want %d", seen, len(tc.want))
			}
		})
	}
}
