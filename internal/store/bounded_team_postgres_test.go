package store

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func postgresTestDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("SPARKWING_TEST_PG_URL")
	if dsn == "" {
		if os.Getenv("SPARKWING_REQUIRE_PG") != "" {
			t.Fatal("SPARKWING_REQUIRE_PG is set, so SPARKWING_TEST_PG_URL must name a reachable Postgres")
		}
		t.Skip("SPARKWING_TEST_PG_URL not set; skipping the Postgres dialect")
	}
	return dsn
}

// hack: The released schema has globally unique run IDs. Temporary relations let an
// isolation test vary the team predicate independently of global uniqueness.
func scopedReadTestTx(t *testing.T) *storeTx {
	t.Helper()
	db, err := sql.Open("pgx", postgresTestDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	raw, err := db.BeginTx(context.WithoutCancel(t.Context()), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := raw.Rollback(); err != nil {
			t.Error(err)
		}
	})
	s := &Store{db: db, dialect: DialectPostgres}
	tx, err := s.snapshotTx(t.Context(), raw, false)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func scopeFixtureExec(t *testing.T, tx *storeTx, query string) {
	t.Helper()
	if _, err := tx.execContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresBoundedIdleReadsStayInTeam(t *testing.T) {
	for _, name := range []string{"candidate", "unfinished", "run"} {
		t.Run(name, func(t *testing.T) {
			tx := scopedReadTestTx(t)
			scopeFixtureExec(t, tx, `CREATE TEMP TABLE runs(team text,id text,claim_spec_json bytea,dispatch text,plan_accepted_generation bigint,intake_mode text,sealed_at bigint,cancel_requested_at bigint,finished_at bigint)`)
			scopeFixtureExec(t, tx, `CREATE TEMP TABLE nodes(team text,run_id text,node_id text,status text,claimed_by text,ready_at bigint,cancel_requested_at bigint)`)
			// hack: Put the foreign row first so an unscoped QueryRow reads its run.
			scopeFixtureExec(t, tx, `INSERT INTO runs VALUES ('b','shared','{}','controller',1,'execute',1,1,NULL),
 ('a','shared','{"award_can_skip_idle_graph":true}','controller',1,'execute',1,NULL,NULL)`)
			scopeFixtureExec(t, tx, `INSERT INTO nodes VALUES ('b','shared','job','pending',NULL,NULL,NULL),
 ('a','shared','job','pending',NULL,1,NULL)`)
			if name == "unfinished" {
				scopeFixtureExec(t, tx, `UPDATE nodes SET status='done' WHERE team='a'`)
				scopeFixtureExec(t, tx, `UPDATE nodes SET ready_at=1 WHERE team='b'`)
			}
			if name == "run" {
				scopeFixtureExec(t, tx, `UPDATE nodes SET ready_at=1 WHERE team='b'`)
			}
			// hack: A rejected declaration identifies the path past the run and witness
			// reads without depending on admission or the billing configuration.
			ref := runspec.NodeRef{RunID: "shared", NodeID: "job"}
			row := runstate.NodeRow{Ref: ref, Spec: []byte("[]")}
			actor := controllerActor("shared")
			handled, err := settleIdleControllerJobTx(t.Context(), tx, "a", ref, &actor, name == "unfinished", &row)
			if name == "unfinished" {
				if handled || err != nil {
					t.Fatalf("foreign job witnessed a live run: handled=%t error=%v", handled, err)
				}
			} else if !handled || err == nil || !strings.Contains(err.Error(), "declaration must be an object") {
				t.Fatalf("foreign state blocked the local read: handled=%t error=%v", handled, err)
			}
		})
	}
}

func TestPostgresBootstrapProjectionReadStaysInTeam(t *testing.T) {
	tx := scopedReadTestTx(t)
	scopeFixtureExec(t, tx, `CREATE TEMP TABLE runs(team text,id text,request_json bytea,claim_spec_json bytea)`)
	scopeFixtureExec(t, tx, `INSERT INTO runs VALUES
 ('b','shared','{"version":1,"run_id":"shared","hash":"foreign"}','{"award_request_hash":"foreign","award_engine":{"version":"foreign"},"resolved":{"settings":{"options":{}}}}'),
 ('a','shared','{"version":1,"run_id":"shared","hash":"local"}','{"award_request_hash":"local","award_engine":{"version":"local"},"resolved":{"settings":{"options":{}}}}')`)
	_, spec, err := readBootstrapClaimSpecTx(t.Context(), tx, "a", "shared")
	if err != nil || spec == nil || spec.Resolved.Engine.Version != "local" {
		t.Fatalf("bootstrap projection = %+v, %v", spec, err)
	}
}

func TestPostgresClockedBillingReadStaysInTeam(t *testing.T) {
	tx := scopedReadTestTx(t)
	scopeFixtureExec(t, tx, `CREATE TEMP TABLE billing_awards(
 team text,reservation_id text,capability_prefix text,run_id text,node_id text,generation bigint,payer_team text,
 metered boolean,executor_class text,billing_start text,unit_kind text,billing_unit text,awarded_at bigint,
 settled_at bigint,stop_reason text,drain_deadline_at bigint)`)
	scopeFixtureExec(t, tx, `INSERT INTO billing_awards VALUES
 ('b','shared','foreign','run','job',1,'b',true,'cloud','compute','node','job',1,NULL,'',NULL),
 ('a','shared','local','run','job',1,'a',true,'cloud','compute','node','job',1,NULL,'',NULL)`)
	var sampled time.Time
	award, err := readBillingAwardAtTx(t.Context(), tx, "a", "shared", &sampled)
	if err != nil || award.prefix != "local" || sampled.IsZero() {
		t.Fatalf("billing award = %q, clock=%v, err=%v", award.prefix, sampled, err)
	}
}

func TestPostgresClockedAwardInputsStayInTeam(t *testing.T) {
	tx := scopedReadTestTx(t)
	// hack: The preliminary lookup discovers scope by globally unique run ID in
	// production. Here the node read selects the only nonterminal job.
	tx.snapshotRead = true
	scopeFixtureExec(t, tx, `CREATE TEMP TABLE runs(team text,id text,status text,cancel_requested_at bigint,repo_key text,
 repo_display text,request_json bytea,claim_spec_json bytea,spec_json bytea)`)
	scopeFixtureExec(t, tx, `CREATE TEMP TABLE nodes(team text,run_id text,node_id text,status text,claimed_by text,
 capability_prefix text,generation bigint,attempt bigint,lease_expires_at bigint,cancel_requested_at bigint,spec_json bytea)`)
	scopeFixtureExec(t, tx, `CREATE TEMP TABLE triggers(team text,id text,expires_at bigint)`)
	scopeFixtureExec(t, tx, `INSERT INTO runs VALUES
 ('b','shared','running',NULL,'foreign','foreign','{}','{}','{}'),
 ('a','shared','running',NULL,'local','local','{}','{}','{}')`)
	scopeFixtureExec(t, tx, `INSERT INTO nodes VALUES
 ('b','shared','job','done',NULL,'',1,1,NULL,NULL,'{}'),
 ('a','shared','job','pending',NULL,'',0,0,NULL,NULL,'{}')`)
	scopeFixtureExec(t, tx, `INSERT INTO triggers VALUES ('b','shared',11),('a','shared',22)`)
	id, err := encodeAwardUnit(UnitRef{Kind: capability.UnitNode, RunID: "shared", NodeID: "job"})
	if err != nil {
		t.Fatal(err)
	}
	var sampled time.Time
	row, err := tx.operator.loadAwardRowAtTx(t.Context(), tx, capability.AwardSpec{Unit: capability.UnitNode, UnitID: id}, &sampled)
	if err != nil || row.team != "a" || row.repo != "local" || !row.expiry.Valid || row.expiry.Int64 != 22 || sampled.IsZero() {
		t.Fatalf("clocked award: team=%s repo=%q expiry=%v clock=%v error=%v", row.team, row.repo, row.expiry, sampled, err)
	}
}

func TestPostgresClockedSessionEpochReadStaysInTeam(t *testing.T) {
	tx := scopedReadTestTx(t)
	scopeFixtureExec(t, tx, `CREATE TEMP TABLE sessions(hash text,credential_epoch text,principal text,team text,account_id text,
 capability_prefix text,created_at bigint,expires_at bigint,revoked_at bigint)`)
	scopeFixtureExec(t, tx, `CREATE TEMP TABLE session_membership_epochs(session_hash text,team text,epoch bigint)`)
	scopeFixtureExec(t, tx, `INSERT INTO sessions VALUES ('session','','account','a','account','',1,2,NULL)`)
	scopeFixtureExec(t, tx, `INSERT INTO session_membership_epochs VALUES ('session','b',44),('session','a',22)`)
	child := authorityNode{principal: capability.Principal{Capability: capability.Capability{Team: "a"}}}
	var sampled time.Time
	node, err := tx.operator.readAuthorityNodeAtTx(t.Context(), tx, capability.AuthorityRef{Kind: capability.AuthoritySession, ID: "session"}, &sampled, child)
	if err != nil || node.requirement == nil || node.requirement.Epoch != 22 || sampled.IsZero() {
		t.Fatalf("scoped epoch = %+v, clock=%v, error=%v", node.requirement, sampled, err)
	}
}
