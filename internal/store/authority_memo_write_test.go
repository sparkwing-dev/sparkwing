package store

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

// safety: TestAuthorityWalkReadsOnlyItsInputTables keeps this list of tables verification reads complete.
var authorityInputTables = []string{"accounts", "capabilities", "membership_epochs", "memberships", "session_membership_epochs", "sessions", "teams"}

func TestAuthorityStatementClassifierForgetsWhatItCannotProve(t *testing.T) {
	forgets := []string{
		"UPDATE capabilities SET last_used_at=? WHERE prefix=? AND COALESCE(team,'')=?",
		"INSERT INTO membership_epochs(team,account_id,epoch) VALUES (?,?,1) ON CONFLICT(team,account_id) DO UPDATE SET epoch=membership_epochs.epoch+1",
		"INSERT INTO session_membership_epochs(session_hash,team,epoch) SELECT s.hash,m.team,0 FROM sessions s JOIN memberships m ON m.account_id=s.account_id ON CONFLICT(session_hash,team) DO NOTHING",
		"INSERT INTO team_deletions(slug,requested_at) VALUES (?,?)",
		"DELETE FROM sessions WHERE hash=? RETURNING hash,account_id",
		"DELETE FROM accounts WHERE id = ?",
		"UPDATE teams SET members_can_add_machines=? WHERE name=?",
		"UPDATE memberships SET role = ? WHERE team = ? AND account_id = ?",
		"INSERT INTO a_table_added_later(team) VALUES (?)",
		`UPDATE "nodes" SET lease_expires_at=? WHERE team=?`,
		"UPDATE public.nodes SET lease_expires_at=? WHERE team=?",
		"update Capabilities set revoked_at=?",
		"WITH moved AS (UPDATE nodes SET status='done' RETURNING team) UPDATE capabilities SET revoked_at=1 WHERE team IN (SELECT team FROM moved)",
		"WITH gone AS (DELETE FROM capabilities WHERE prefix=? RETURNING prefix) INSERT INTO events(team) SELECT prefix FROM gone",
		"UPDATE nodes SET lease_expires_at=?; UPDATE capabilities SET revoked_at=?",
		"SELECT pg_advisory_xact_lock(hashtext(?)); DELETE FROM sessions",
		"SELECT revoke_every_session()",
		"INSERT OR REPLACE INTO nodes(team) VALUES (?)",
		"ROLLBACK TO SAVEPOINT admission_set",
		"TRUNCATE nodes",
		"",
	}
	for _, q := range forgets {
		if keepsAuthority(q) {
			t.Errorf("classifier kept verified authority across %q", q)
		}
	}
	keeps := []string{
		"UPDATE nodes SET lease_expires_at=?,last_heartbeat=? WHERE team=? AND run_id=? AND node_id=?",
		"update nodes set lease_expires_at=? where team=?",
		"INSERT INTO credit_charges (team, id) VALUES (?, ?)",
		"INSERT INTO admission_work(team,run_id,node_id) VALUES(?,?,?) ON CONFLICT(team,run_id,node_id) DO UPDATE SET arrived_at=excluded.arrived_at",
		"DELETE FROM concurrency_holders WHERE team=? AND run_id=?",
		"SELECT pg_advisory_xact_lock(hashtext(?))",
		"SAVEPOINT admission_set",
		"RELEASE SAVEPOINT admission_set",
	}
	for _, q := range keeps {
		if !keepsAuthority(q) {
			t.Errorf("classifier forgot verified authority across authority-free %q", q)
		}
	}
	for _, table := range authorityFreeTables {
		if slices.Contains(authorityInputTables, table) || table == "team_deletions" {
			t.Errorf("authority-free table %s is read by authority verification or records a team's end", table)
		}
	}
}

var authorityWalkTable = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|UPDATE|INTO)\s+([a-z_][a-z0-9_]*)`)

func TestAuthorityWalkReadsOnlyItsInputTables(t *testing.T) {
	s, recording := singleCursorStore(t)
	rewriteSchemaExec(t, s.db, "INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1)")
	root := authorityRoot("root", "a")
	authorityPersist(t, s, root)
	bearer := authorityRoot("bearer", "a")
	bearer.Parent = &capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
	authorityPersist(t, s, bearer)
	member := authorityMember(t, s, "member", RoleEditor)
	token := authorityRoot("token", "a")
	token.Subject = capability.Subject{Kind: capability.SubjectAccount, ID: "member"}
	token.Grants = []capability.Grant{capability.RunsRead}
	token.Parent = &member.Authority
	tokenExpiry := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	token.ExpiresAt = &tokenExpiry
	persistWithOrigin(t, s, token, &CapabilityOrigin{Kind: capability.ProvisionMember, Requirement: &authorityRequirement{Account: "member"}})
	machine := authorityRoot("machine", "a")
	persistWithOrigin(t, s, machine, &CapabilityOrigin{Kind: capability.ProvisionMachine, Personal: true, RegistrationID: "runner:a:mine", Requirement: &authorityRequirement{Account: "member", MembersCanAddMachines: true}})
	s.testOnlyExec(t, "INSERT INTO accounts(id,email,created_at,updated_at) VALUES ('solo','solo@example.test',1,1)")
	s.testOnlyExec(t, "INSERT INTO sessions(hash,principal,scopes,created_at,expires_at,account_id) VALUES ('solo','solo','',1,?,'solo')", time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	solo := capability.AuthorityRef{Kind: capability.AuthoritySession, ID: "solo"}
	read := map[string]bool{}
	recording.beforeQuery = func(query string) error {
		for _, match := range authorityWalkTable.FindAllStringSubmatch(query, -1) {
			read[match[1]] = true
		}
		return nil
	}
	refs := []capability.AuthorityRef{{Kind: capability.AuthorityCapability, ID: bearer.Prefix}, {Kind: capability.AuthorityCapability, ID: token.Prefix}, {Kind: capability.AuthorityCapability, ID: machine.Prefix}, member.Authority, solo}
	for _, ref := range refs {
		for _, lock := range []bool{true, false} {
			if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
				clear(read)
				_, err := authorityChainTx(t.Context(), tx, ref, lock)
				return err
			}); err != nil {
				t.Fatalf("resolve %s locked=%v: %v", ref.ID, lock, err)
			}
			for table := range read {
				if !slices.Contains(authorityInputTables, table) {
					t.Errorf("resolving %s (locked %v) read %s, which authorityInputTables omits", ref.ID, lock, table)
				}
			}
		}
	}
}

func rememberedAuthorityFixture(t *testing.T) (*Store, *authorizationConnection, capability.AuthorityRef) {
	t.Helper()
	s, recording := singleCursorStore(t)
	rewriteSchemaExec(t, s.db, "INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1)")
	root := authorityRoot("root", "a")
	authorityPersist(t, s, root)
	child := authorityRoot("child", "a")
	child.Parent = &capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
	authorityPersist(t, s, child)
	s.dialect = DialectPostgres
	return s, recording, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: child.Prefix}
}

func TestLockedAuthorityIsKeptAcrossAuthorityFreeWritesOnly(t *testing.T) {
	for _, tc := range []struct {
		name, write string
		kept        bool
	}{
		{"job lease", "UPDATE nodes SET lease_expires_at=1 WHERE team='a'", true},
		{"run row, whose deletion cascades to bound credentials", "UPDATE runs SET status=status WHERE team='a'", false},
		{"own credential", "UPDATE capabilities SET last_used_at=1 WHERE prefix='child'", false},
		{"team row", "UPDATE teams SET updated_at=1 WHERE name='a'", false},
		{"membership epoch insert", "INSERT INTO membership_epochs(team,account_id,epoch) SELECT 'a',id,1 FROM accounts WHERE 0=1", false},
		{"unrecognized statement shape", "INSERT OR IGNORE INTO nodes(team) SELECT team FROM nodes WHERE 0=1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, recording, ref := rememberedAuthorityFixture(t)
			reads := countAncestorReads(recording)
			if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
				if _, err := tx.ResolveAuthority(t.Context(), ref); err != nil {
					return err
				}
				if _, err := tx.execContext(t.Context(), tc.write); err != nil {
					return err
				}
				before := *reads
				if _, err := tx.ResolveAuthority(t.Context(), ref); err != nil {
					return err
				}
				if kept := *reads == before; kept != tc.kept {
					t.Fatalf("after %q the resolution read ancestry %d times, want kept %v", tc.write, *reads-before, tc.kept)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSavepointRollbackForgetsVerifiedAuthority(t *testing.T) {
	s, recording, ref := rememberedAuthorityFixture(t)
	reads := countAncestorReads(recording)
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		trial, err := savepointTx(t.Context(), tx, "trial")
		if err != nil {
			return err
		}
		if _, err := tx.ResolveAuthority(t.Context(), ref); err != nil {
			return err
		}
		if err := trial.rollback(t.Context(), tx); err != nil {
			return err
		}
		if len(tx.authorityLocks) != 0 {
			t.Fatalf("rollback kept %d authority locks taken after its savepoint", len(tx.authorityLocks))
		}
		before := *reads
		if _, err := tx.ResolveAuthority(t.Context(), ref); err != nil {
			return err
		}
		if *reads-before != 4 {
			t.Fatalf("resolution after a savepoint rollback read ancestry %d times, want discovery and locked verification (4)", *reads-before)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTeamlessAccountSessionIsReadAgainAfterAnyWrite(t *testing.T) {
	s, recording := singleCursorStore(t)
	rewriteSchemaExec(t, s.db, "INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1)")
	s.testOnlyExec(t, "INSERT INTO accounts(id,email,created_at,updated_at) VALUES ('solo','solo@example.test',1,1)")
	s.testOnlyExec(t, "INSERT INTO sessions(hash,principal,scopes,created_at,expires_at,account_id) VALUES ('solo','solo','',1,?,'solo')", time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	s.dialect = DialectPostgres
	accountReads := 0
	recording.beforeQuery = func(query string) error {
		if strings.HasPrefix(query, "SELECT id FROM accounts WHERE id=") {
			accountReads++
		}
		return nil
	}
	ref := capability.AuthorityRef{Kind: capability.AuthoritySession, ID: "solo"}
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		if _, err := tx.ResolveAuthority(t.Context(), ref); err != nil {
			return err
		}
		if _, err := tx.execContext(t.Context(), "UPDATE nodes SET lease_expires_at=1 WHERE team='a'"); err != nil {
			return err
		}
		before := accountReads
		if _, err := tx.ResolveAuthority(t.Context(), ref); err != nil {
			return err
		}
		if accountReads == before {
			t.Fatal("teamless session kept its unlocked account check across a write")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestKeptAuthorityStillExpiresAtTheTransactionClock(t *testing.T) {
	s := authorityStore(t)
	now := s.now()
	s.clock = func() time.Time { return now }
	root := authorityRoot("root", "a")
	expires := now.Add(time.Minute)
	root.ExpiresAt = &expires
	authorityPersist(t, s, root)
	child := authorityRoot("child", "a")
	child.Parent = &capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
	authorityPersist(t, s, child)
	ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: child.Prefix}
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		if _, err := tx.ResolveAuthority(t.Context(), ref); err != nil {
			return err
		}
		if _, err := tx.execContext(t.Context(), "UPDATE nodes SET lease_expires_at=1 WHERE team='a'"); err != nil {
			return err
		}
		now = expires
		_, err := tx.ResolveAuthority(t.Context(), ref)
		requireUnauthenticated(t, err, "kept ancestor resolved at its expiry")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLockedResolutionUnderHeldLocksReadsAncestryOnce(t *testing.T) {
	s, recording, ref := rememberedAuthorityFixture(t)
	reads := countAncestorReads(recording)
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		if err := tx.operator.lockAuthorityTx(t.Context(), tx, []capability.AuthorityRef{ref}); err != nil {
			return err
		}
		before := *reads
		if _, err := tx.ResolveAuthority(t.Context(), ref); err != nil {
			return err
		}
		if *reads-before != 2 {
			t.Fatalf("resolution under held locks read ancestry %d times, want one walk of 2 ancestors", *reads-before)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAbsentOptionalRowIsNeverRecordedAsHeld(t *testing.T) {
	s, recording := singleCursorStore(t)
	lockQueries := 0
	recording.beforeQuery = func(query string) error {
		if strings.HasPrefix(query, "SELECT prefix FROM capabilities WHERE prefix=") {
			lockQueries++
		}
		return nil
	}
	key := authorityLockKey(authorityLock{ref: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "ghost"}})
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		if err := acquireLockRows(t.Context(), tx, lockSet{rows: []rowLock{{key: key, optional: true}}}); err != nil {
			return err
		}
		if heldAuthorityLocks(tx, lockSet{rows: []rowLock{{key: key}}}) {
			t.Fatal("a lock that found no row counts as held")
		}
		err := acquireLockRows(t.Context(), tx, lockSet{rows: []rowLock{{key: key}}})
		if lockQueries != 2 || !errors.Is(err, errAuthorityChanged) {
			t.Fatalf("required lock after an absent optional one sent %d lock queries and returned %v, want it asked again and refused", lockQueries, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
