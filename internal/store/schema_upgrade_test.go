package store_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

const buildTrustSchema35 = `CREATE TABLE team_build_trust (
    team TEXT NOT NULL REFERENCES teams(name) PRIMARY KEY,
    trust_local_builds BIGINT NOT NULL DEFAULT 0 CHECK(trust_local_builds IN (0,1))
)`

func addSchema35BuildTrust(t *testing.T, st *store.Store) {
	t.Helper()
	store.DropRunEventSchemaForTest(t, st)
	if _, err := st.DB().Exec(`ALTER TABLE nodes DROP COLUMN group_wait_started_at`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(buildTrustSchema35); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaUpgradeRemovesBuildTrustFromVersion36AndPreservesConfiguredInstall(t *testing.T) {
	target := storetest.New(t)
	cipher := drillCipher(t)
	st := target.Open(t, store.WithPolicies(func(*store.Store) (store.Policies, error) {
		return store.Policies{Intake: storetest.IntakePolicy{}, SessionKeys: cipher}, nil
	}))
	populateInstall(t, st, cipher)
	for _, statement := range []string{
		`INSERT INTO local_runner_instances(id,capability_prefix,machine,pid,process_birth,version,build_identity,state) SELECT 'kept-runner',prefix,'kept-machine',1,'kept-birth','kept-version','kept-build','active' FROM capabilities WHERE subject_id='runner-1'`,
		`INSERT INTO github_app_installations(installation_id,team,account_id,account_login,account_type,created_at,updated_at) VALUES(35,'default',35,'kept-owner','Organization',1,1)`,
		`INSERT INTO github_runner_bindings(team,repository_id,repository_owner_id,repository,created_at,repo_key,installation_id) VALUES('default',35,35,'kept-owner/repo',1,'github.com/kept-owner/repo',35)`,
		`INSERT INTO github_actions_approvals(team,repository_id,workflow,runner,workflow_ref,approval_id) VALUES('default',35,'worker.yml','ubuntu-latest','refs/heads/worker','kept-approval')`,
		`INSERT INTO github_actions_dispatches(receipt,team,run_id,node_id,queue_started_at,generation,approval_id,installation_id,repository_id,repository_owner_id,repository,workflow,workflow_ref,runner,policy_revision,state) VALUES('kept-receipt','default','drill-run-0','node-0',1,1,'kept-approval',35,35,35,'kept-owner/repo','worker.yml','refs/heads/worker','ubuntu-latest','kept-policy','accepted')`,
		`INSERT INTO cron_schedules(id,repo_path,pipeline,cron,tz,overlap,catch_up_ns,armed_at,updated_at,cursor_at,team,repo_key,github_installation_id,github_repository_id) VALUES('kept-schedule','/repo','nightly','0 * * * *','UTC','skip',0,1,1,1,'default','github.com/kept-owner/repo',35,35)`,
		// safety: the schema 60 upgrade records a reason on settled runs, so the fixture's runs already carry it.
		`UPDATE runs SET code_name_unknown=CASE WHEN sealed_at IS NOT NULL THEN 'the run''s plan was sealed before code was named' WHEN finished_at IS NOT NULL THEN 'the run ended before its code was named' ELSE '' END`,
	} {
		if _, err := st.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	queries := []string{
		`SELECT * FROM teams ORDER BY name`, `SELECT * FROM secrets ORDER BY name`,
		`SELECT * FROM capabilities ORDER BY prefix`, `SELECT * FROM local_runner_instances ORDER BY id`,
		`SELECT * FROM github_app_installations ORDER BY installation_id`, `SELECT * FROM github_runner_bindings ORDER BY repository_id`,
		`SELECT * FROM github_actions_approvals ORDER BY approval_id`, `SELECT * FROM github_actions_dispatches ORDER BY receipt`,
		`SELECT * FROM cron_schedules ORDER BY id`, `SELECT * FROM runs ORDER BY id`, `SELECT * FROM nodes ORDER BY node_id`,
	}
	rowsBefore := snapshotRows(t, st, queries)
	before := fingerprintInstall(t, st, cipher)
	store.PrepareSchema36ForTest(t, st)
	if _, err := st.DB().Exec(`INSERT INTO team_build_trust(team,trust_local_builds) VALUES ('default',1)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	if got := snapshotRows(t, upgraded, queries); got != rowsBefore {
		t.Fatal("configured rows changed during schema 36 upgrade")
	}
	after := fingerprintInstall(t, upgraded, cipher)
	before.Schema = store.ExpectedSchemaVersion()
	if before.String() != after.String() {
		t.Fatal("configured install changed during schema upgrade")
	}
	for _, query := range []string{
		`SELECT COUNT(*) FROM local_runner_instances WHERE id='kept-runner' AND machine='kept-machine' AND build_identity='kept-build' AND state='active'`,
		`SELECT COUNT(*) FROM teams WHERE name='default'`,
		`SELECT COUNT(*) FROM github_app_installations WHERE installation_id=35 AND account_login='kept-owner'`,
		`SELECT COUNT(*) FROM github_runner_bindings WHERE repository_id=35 AND installation_id=35`,
		`SELECT COUNT(*) FROM github_actions_approvals WHERE approval_id='kept-approval' AND workflow_ref='refs/heads/worker'`,
		`SELECT COUNT(*) FROM github_actions_dispatches WHERE receipt='kept-receipt' AND state='accepted' AND policy_revision='kept-policy'`,
		`SELECT COUNT(*) FROM cron_schedules WHERE id='kept-schedule' AND cron='0 * * * *' AND github_installation_id=35`,
	} {
		var count int
		if err := upgraded.DB().QueryRow(query).Scan(&count); err != nil || count != 1 {
			t.Fatalf("configured record after upgrade: count=%d, error=%v, query=%s", count, err, query)
		}
	}
	if _, err := upgraded.DB().Exec(`SELECT * FROM team_build_trust`); err == nil {
		t.Fatal("schema 37 retained build trust")
	}
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	if got := snapshotRows(t, target.Open(t), queries); got != rowsBefore {
		t.Fatal("reopen changed configured rows")
	}
}

func schema30Store(t *testing.T, target *storetest.Target) {
	t.Helper()
	st := target.Open(t)
	dropActionsSchema(t, st)
	store.DropRunEventSchemaForTest(t, st)
	for _, statement := range []string{
		`INSERT INTO teams(name,created_at,updated_at) VALUES ('kept',1,1)`,
		`INSERT INTO secrets(team,name,value,principal,created_at,updated_at) VALUES ('kept','TOKEN','sealed-configuration','fixture',1,1)`,
		buildTrustSchema35,
		`ALTER TABLE nodes DROP COLUMN group_wait_started_at`,
		`DROP INDEX idx_runs_live_children`,
		`DROP TABLE local_runner_instances`,
		`DROP TABLE local_run_secrets`,
		`DROP TABLE local_machine_admission`,
		`UPDATE sparkwing_schema_version SET version=30, baseline_digest='d0f42d8e52dd4ce999ace44a3767b6302d87e54c3b79dd544dfc5cd1ff8c0cf4'`,
	} {
		if _, err := st.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

const schema45Digest = "025d47af18db1982cc04438f2da81cfcf08d1c1a63f4e6aeb78de11f352a485e"

func schema45Store(t *testing.T, target *storetest.Target) {
	t.Helper()
	st := target.Open(t)
	store.RewindToSchema45ForTest(t, st)
	if _, err := st.DB().Exec(`UPDATE sparkwing_schema_version SET version=45, baseline_digest='` + schema45Digest + `'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresSchema49BuildsReaperIndexesFromShippedSchema48(t *testing.T) {
	target := storetest.NewPostgres(t)
	mutate(t, store.DialectPostgres, target.DSN(), store.Schema48DDLForTest(t, store.DialectPostgres))
	mutate(t, store.DialectPostgres, target.DSN(), `INSERT INTO teams(name,created_at,updated_at) VALUES ('default',1,1)`)
	upgraded := target.Open(t)
	fresh := storetest.OpenPostgres(t)
	const indexes = `SELECT indexname || ' ' || replace(indexdef, current_schema() || '.', '') FROM pg_indexes
WHERE schemaname=current_schema() AND tablename IN ('runs','nodes','triggers','eval_units') ORDER BY indexname`
	if got, want := column(t, upgraded.DB(), indexes), column(t, fresh.DB(), indexes); !reflect.DeepEqual(got, want) {
		t.Fatalf("upgraded indexes differ from a fresh store's: %s", shapeDiff(strings.Join(got, "\n"), strings.Join(want, "\n")))
	}
	if got, want := schemaStamp(t, upgraded), schemaStamp(t, fresh); got != want {
		t.Fatalf("upgraded stamp %q, fresh %q", got, want)
	}
	var noQueueCounters bool
	err := upgraded.DB().QueryRow(`SELECT to_regclass('queue_state_counts') IS NULL AND to_regclass('queue_state_count_delta') IS NULL`).Scan(&noQueueCounters)
	if err != nil || !noQueueCounters {
		t.Fatalf("upgraded PostgreSQL has queue counter tables: %v", err)
	}
}

// safety: retirementSourceStore rewinds a fresh store to an earlier shipped schema an upgrade starts from.
func retirementSourceStore(t *testing.T, target *storetest.Target, version int) {
	t.Helper()
	st := target.Open(t)
	switch version {
	case 58:
		store.RewindToSchema58ForTest(t, st)
	case 56:
		store.RewindToSchema56ForTest(t, st)
	case 55:
		store.RewindToSchema55ForTest(t, st)
	case 53:
		store.RewindToSchema53ForTest(t, st)
	case 52:
		store.RewindToSchema52ForTest(t, st)
	case 51:
		store.RewindToSchema51ForTest(t, st)
	case 50:
		store.RewindToSchema50ForTest(t, st)
	case 49:
		store.RewindToSchema49ForTest(t, st)
	case 48:
		store.RewindToSchema48ForTest(t, st)
	case 47, 46:
		store.RewindToSchema47ForTest(t, st)
		if version == 46 {
			if _, err := st.DB().Exec(`ALTER TABLE runs DROP COLUMN claim_spec_json`); err != nil {
				t.Fatal(err)
			}
		}
	default:
		t.Fatalf("no rewind to schema %d", version)
	}
	if _, err := st.DB().Exec(storetest.Rebind(st, `UPDATE sparkwing_schema_version SET version=?, baseline_digest=?`), version, store.SchemaDigestForTest(version)); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaUpgradeAddsRetirementMarksAndPinsFromEarlierSchemas(t *testing.T) {
	for _, version := range []int{51, 50, 49, 48, 47, 46} {
		t.Run(fmt.Sprintf("from schema %d", version), func(t *testing.T) {
			target := storetest.New(t)
			retirementSourceStore(t, target, version)
			upgraded := target.Open(t)
			fresh := storetest.New(t).Open(t)
			if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
				t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
			}
			if got, want := runIndexes(t, upgraded), runIndexes(t, fresh); got != want || !strings.Contains(got, "idx_runs_team_finished ") {
				t.Fatalf("upgraded run indexes differ from a fresh store's: %s", shapeDiff(got, want))
			}
			if a, b := schemaStamp(t, upgraded), schemaStamp(t, fresh); a != b {
				t.Fatalf("upgraded stamp %q, fresh %q", a, b)
			}
			if err := upgraded.Close(); err != nil {
				t.Fatal(err)
			}
			if err := target.Open(t).Close(); err != nil {
				t.Fatalf("reopen upgraded store: %v", err)
			}
		})
	}
}

func TestSchemaUpgradeRestoresStorageLookupIndexesFromSchema56(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *storetest.Target{"sqlite": storetest.NewSQLite, "postgres": storetest.NewPostgres} {
		t.Run(name, func(t *testing.T) {
			target := open(t)
			retirementSourceStore(t, target, 56)
			upgraded, fresh := target.Open(t), open(t).Open(t)
			for _, table := range []string{"capabilities", "blob_records"} {
				if got, want := tableIndexes(t, upgraded, table), tableIndexes(t, fresh, table); got != want {
					t.Fatalf("upgraded %s indexes differ from a fresh store's: %s", table, shapeDiff(got, want))
				}
			}
			if got, want := schemaStamp(t, upgraded), schemaStamp(t, fresh); got != want {
				t.Fatalf("upgraded stamp %q, fresh %q", got, want)
			}
		})
	}
}

func TestSchemaUpgradeAddsRunnerInventoryIndexesFromSchema55(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *storetest.Target{"sqlite": storetest.New, "postgres": storetest.NewPostgres} {
		t.Run(name, func(t *testing.T) {
			target := open(t)
			retirementSourceStore(t, target, 55)
			upgraded := target.Open(t)
			tenant := teststore.ForTeam(t, upgraded, store.DefaultTeam)
			if snapshot, err := tenant.ReadRunners(t.Context()); err != nil || len(snapshot.Runners) != 0 {
				t.Fatalf("runner inventory after upgrade: %+v, %v", snapshot.Runners, err)
			}
			fresh := open(t).Open(t)
			for _, table := range []string{"capabilities", "eval_units"} {
				if got, want := tableIndexes(t, upgraded, table), tableIndexes(t, fresh, table); got != want {
					t.Fatalf("upgraded %s indexes differ from a fresh store's: %s", table, shapeDiff(got, want))
				}
			}
			if got, want := schemaStamp(t, upgraded), schemaStamp(t, fresh); got != want {
				t.Fatalf("upgraded stamp %q, fresh %q", got, want)
			}
		})
	}
}

func TestSchemaUpgradeAddsTheAwardScheduleIndexFromSchema53(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *storetest.Target{"sqlite": storetest.New, "postgres": storetest.NewPostgres} {
		t.Run(name, func(t *testing.T) {
			target := open(t)
			retirementSourceStore(t, target, 53)
			upgraded := target.Open(t)
			fresh := open(t).Open(t)
			if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
				t.Fatalf("schema 53 upgrade differs from a fresh store: %s", shapeDiff(a, b))
			}
			if got, want := tableIndexes(t, upgraded, "nodes"), tableIndexes(t, fresh, "nodes"); got != want || !strings.Contains(got, "idx_nodes_award_schedule_pending ") || !strings.Contains(got, "idx_nodes_run_unfinished ") {
				t.Fatalf("upgraded node indexes differ from a fresh store's: %s", shapeDiff(got, want))
			}
		})
	}
}

func TestSchemaUpgradeAddsTheCapabilitySubjectIndexFromSchema52(t *testing.T) {
	target := storetest.New(t)
	retirementSourceStore(t, target, 52)
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("schema 52 upgrade differs from a fresh store: %s", shapeDiff(a, b))
	}
	if got, want := tableIndexes(t, upgraded, "capabilities"), tableIndexes(t, fresh, "capabilities"); got != want || !strings.Contains(got, "idx_capabilities_subject_root ") {
		t.Fatalf("upgraded capability indexes differ from a fresh store's: %s", shapeDiff(got, want))
	}
	if a, b := schemaStamp(t, upgraded), schemaStamp(t, fresh); a != b {
		t.Fatalf("upgraded stamp %q, fresh %q", a, b)
	}
}

func TestFailedRetirementUpgradeLeavesTheEarlierStoreUnchanged(t *testing.T) {
	target := storetest.New(t)
	retirementSourceStore(t, target, 51)
	location, dialect := target.Path(), store.DialectSQLite
	if location == "" {
		location, dialect = target.DSN(), store.DialectPostgres
	}
	// safety: the planted name fails a later statement after the marker table and earlier indexes are built.
	mutate(t, dialect, location, `CREATE INDEX idx_cron_fires_run ON cron_fires(team)`)
	const retirementFrom = 51
	step := fmt.Sprintf("upgrade store schema %d to %d", retirementFrom, retirementFrom+1)
	if st, err := target.TryOpen(); err == nil {
		_ = st.Close()
		t.Fatal("upgrade succeeded over a conflicting index")
	} else if !strings.Contains(err.Error(), step) || !strings.Contains(err.Error(), "the store is unchanged") {
		t.Fatalf("refusal %q does not name the failed step", err)
	}
	mutate(t, dialect, location, `DROP INDEX idx_cron_fires_run`)
	if dialect == store.DialectSQLite {
		// hack: the failed attempt's backup name carries the one-second timestamp the retry would use.
		backups, err := filepath.Glob(fmt.Sprintf("%s.schema-%d-*.bak", location, retirementFrom))
		if err != nil || len(backups) != 1 {
			t.Fatalf("failed upgrade backups %q: %v", backups, err)
		}
		if err := os.Remove(backups[0]); err != nil {
			t.Fatal(err)
		}
	}
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("retried upgrade differs: %s", shapeDiff(a, b))
	}
	if a, b := schemaStamp(t, upgraded), schemaStamp(t, fresh); a != b {
		t.Fatalf("retried upgrade stamp %q, fresh %q", a, b)
	}
}

// safety: schemaShape compares index names only, so the definitions of the run indexes are compared here.
func runIndexes(t *testing.T, st *store.Store) string {
	t.Helper()
	return tableIndexes(t, st, "runs")
}

// safety: tableIndexes lists each of table's indexes with its definition, which schemaShape leaves out.
func tableIndexes(t *testing.T, st *store.Store, table string) string {
	t.Helper()
	query := `SELECT name || ' ' || sql FROM sqlite_master WHERE type='index' AND tbl_name=? AND sql IS NOT NULL ORDER BY name`
	if st.Dialect() == store.DialectPostgres {
		query = `SELECT indexname || ' ' || replace(indexdef, current_schema() || '.', '') FROM pg_indexes WHERE schemaname=current_schema() AND tablename=$1 ORDER BY 1`
	}
	rows, err := st.DB().Query(query, table)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

func schemaStamp(t *testing.T, st *store.Store) string {
	t.Helper()
	var version int
	var digest string
	if err := st.DB().QueryRow(`SELECT version, baseline_digest FROM sparkwing_schema_version`).Scan(&version, &digest); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d %s", version, digest)
}

func TestSchemaUpgradeReplacesRunIndexesInVersion45(t *testing.T) {
	target := storetest.New(t)
	schema45Store(t, target)
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
	}
	got, want := runIndexes(t, upgraded), runIndexes(t, fresh)
	if got != want {
		t.Fatalf("upgraded run indexes differ from a fresh store's: %s", shapeDiff(got, want))
	}
	for _, name := range []string{"idx_runs_live ", "idx_runs_list_filter "} {
		if !strings.Contains(got, name) {
			t.Fatalf("upgraded store lacks %s:\n%s", name, got)
		}
	}
	if strings.Contains(got, "idx_runs_live_children") {
		t.Fatalf("upgraded store keeps the live child index:\n%s", got)
	}
	if a, b := schemaStamp(t, upgraded), schemaStamp(t, fresh); a != b {
		t.Fatalf("upgraded stamp %q, fresh %q", a, b)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	if err := target.Open(t).Close(); err != nil {
		t.Fatalf("reopen upgraded store: %v", err)
	}
}

func TestSchemaUpgradeBackfillsClaimInputsFromAcceptedSeal(t *testing.T) {
	target := storetest.New(t)
	f := newStoreRecoveryFixtureAt(t, false, target)
	const spec = `{"resolved":{"guards":{"passed":true},"default_branch":{"set":true,"value":"main"},"settings":{"options":{"requires":{"value":["linux"]}},"jobs":{"job":{}}}}}`
	if _, err := f.s.DB().ExecContext(t.Context(), storetest.Rebind(f.s, `UPDATE runs SET spec_json=? WHERE team=? AND id=?`), []byte(spec), f.tenant.Team(), f.ref.RunID); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		id, status string
		spec       []byte
		offset     int
		finished   any
	}{
		{id: "corrupt", status: "running", spec: []byte{0xff}, offset: 10},
		{id: "history", status: "success", spec: []byte(spec), offset: 20, finished: 2},
	} {
		query := `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days,spec_json,spec_hash,sealed_at,plan_json,plan_hash,finished_at)
			SELECT team,?,number+?,pipeline,?,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days,?,spec_hash,sealed_at,plan_json,plan_hash,? FROM runs WHERE team=? AND id=?`
		if _, err := f.s.DB().ExecContext(t.Context(), storetest.Rebind(f.s, query), fixture.id, fixture.offset, fixture.status, fixture.spec, fixture.finished, f.tenant.Team(), f.ref.RunID); err != nil {
			t.Fatal(err)
		}
	}
	store.RewindToSchema47ForTest(t, f.s)
	if _, err := f.s.DB().Exec(`ALTER TABLE runs DROP COLUMN claim_spec_json`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.DB().Exec(`UPDATE sparkwing_schema_version SET version=46,baseline_digest='f6fda0e94572855088d83073dac64448df85244b994a9d43e35eaf040b955e35'`); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	var seal, projection []byte
	if err := upgraded.DB().QueryRowContext(t.Context(), storetest.Rebind(upgraded, `SELECT spec_json,claim_spec_json FROM runs WHERE team=? AND id=?`), f.tenant.Team(), f.ref.RunID).Scan(&seal, &projection); err != nil {
		t.Fatal(err)
	}
	var got runspec.Spec
	if err := json.Unmarshal(projection, &got); err != nil {
		t.Fatal(err)
	}
	if string(seal) != spec || !got.Resolved.Guards.Passed || got.Resolved.DefaultBranch.Value != "main" ||
		!slices.Equal(got.Resolved.Settings.Options.Requires.Value, []string{"linux"}) || got.Resolved.Settings.Jobs != nil {
		t.Fatalf("seal %s, projected claim inputs %s", seal, projection)
	}
	var skipped int
	if err := upgraded.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM runs WHERE id IN ('corrupt','history') AND claim_spec_json IS NULL`).Scan(&skipped); err != nil || skipped != 2 {
		t.Fatalf("skipped %d seals, want corrupt and finished run: %v", skipped, err)
	}
}

func TestFailedSchema46UpgradeLeavesTheVersion45StoreUnchanged(t *testing.T) {
	target := storetest.New(t)
	schema45Store(t, target)
	location, dialect := target.Path(), store.DialectSQLite
	if location == "" {
		location, dialect = target.DSN(), store.DialectPostgres
	}
	// safety: the planted name fails the second statement after the first has built idx_runs_live.
	mutate(t, dialect, location, `CREATE INDEX idx_runs_list_filter ON runs(team)`)
	if st, err := target.TryOpen(); err == nil {
		_ = st.Close()
		t.Fatal("upgrade succeeded over a conflicting index")
	} else if !strings.Contains(err.Error(), "upgrade store schema 45 to 46") || !strings.Contains(err.Error(), "the store is unchanged") {
		t.Fatalf("refusal %q does not name the failed step", err)
	}
	// safety: only an unchanged schema 45 store, with the child index and without idx_runs_live, upgrades cleanly.
	mutate(t, dialect, location, `DROP INDEX idx_runs_list_filter`)
	if dialect == store.DialectSQLite {
		// hack: the failed attempt's backup name carries the one-second timestamp the retry would use.
		backups, err := filepath.Glob(location + ".schema-45-*.bak")
		if err != nil || len(backups) != 1 {
			t.Fatalf("failed upgrade backups %q: %v", backups, err)
		}
		if err := os.Remove(backups[0]); err != nil {
			t.Fatal(err)
		}
	}
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if got, want := runIndexes(t, upgraded), runIndexes(t, fresh); got != want {
		t.Fatalf("retried upgrade run indexes differ from a fresh store's: %s", shapeDiff(got, want))
	}
	if a, b := schemaStamp(t, upgraded), schemaStamp(t, fresh); a != b {
		t.Fatalf("retried upgrade stamp %q, fresh %q", a, b)
	}
}

func TestSchemaUpgradeAddsLiveChildIndexToVersion33(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	addSchema35BuildTrust(t, st)
	dropActionsSchema(t, st)
	if _, err := st.DB().Exec(`DROP INDEX idx_runs_live_children`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE sparkwing_schema_version SET version=33, baseline_digest='b4ac52448bafd4ea378d1ed2e1d9aec0c610d3a5e27df4a7a780c178f425a47b'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
	}
}

func TestSchemaUpgradeAddsLocalRunnersToVersion32(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	addSchema35BuildTrust(t, st)
	dropActionsSchema(t, st)
	if _, err := st.DB().Exec(`DROP INDEX idx_runs_live_children`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE local_runner_instances`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE sparkwing_schema_version SET version=32, baseline_digest='8229dac48bd08544fb5b2cddfe2f9c9d0f0f3c41968eda4db1591aff9f247f61'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
	}
}

func TestSchemaUpgradeAddsLocalSecretsToVersion31(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	addSchema35BuildTrust(t, st)
	dropActionsSchema(t, st)
	if _, err := st.DB().Exec(`DROP INDEX idx_runs_live_children`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE local_runner_instances`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE local_run_secrets`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE sparkwing_schema_version SET version=31, baseline_digest='c09c6196b47e8c6561edd4f6274c105e5c8d00a8cbe9ec8925c5e0f23a68d236'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
	}
}

func TestSchemaUpgradeAddsMachineAdmissionToVersion30(t *testing.T) {
	target := storetest.New(t)
	schema30Store(t, target)
	st := target.Open(t)
	var secret string
	if err := st.DB().QueryRow(`SELECT value FROM secrets WHERE team='kept' AND name='TOKEN'`).Scan(&secret); err != nil || secret != "sealed-configuration" {
		t.Fatalf("configured secret after upgrade = %q, %v", secret, err)
	}
	if state, err := st.LoadMachineAdmission(t.Context()); err != nil || state != nil {
		t.Fatalf("upgraded machine state = %s, %v; want absent", state, err)
	}
	if err := st.SaveMachineAdmission(t.Context(), []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, st), schemaShape(t, fresh); a != b {
		t.Fatalf("upgraded schema differs from a fresh one:\n%s", shapeDiff(a, b))
	}
}

func TestSchemaUpgradeRefusesEveryOtherStore(t *testing.T) {
	for name, tc := range map[string]struct {
		statement string
		want      []string
	}{
		"unknown 30 digest": {`UPDATE sparkwing_schema_version SET baseline_digest='other'`, []string{`"other" is not the v0.69.2 baseline`, "left the store unchanged", "open it once with Sparkwing v0.69.2"}},
		"missing 30 digest": {`UPDATE sparkwing_schema_version SET baseline_digest=''`, []string{`"<missing>" is not the v0.69.2 baseline`, "left the store unchanged"}},
		"unknown 35 digest": {`UPDATE sparkwing_schema_version SET version=35,baseline_digest='other'`, []string{`"other" is not the schema 35 baseline`, "left the store unchanged"}},
		"missing 35 digest": {`UPDATE sparkwing_schema_version SET version=35,baseline_digest=''`, []string{`"<missing>" is not the schema 35 baseline`, "left the store unchanged"}},
		"unknown 36 digest": {`UPDATE sparkwing_schema_version SET version=36,baseline_digest='other'`, []string{`"other" is not the schema 36 baseline`, "left the store unchanged"}},
		"missing 36 digest": {`UPDATE sparkwing_schema_version SET version=36,baseline_digest=''`, []string{`"<missing>" is not the schema 36 baseline`, "left the store unchanged"}},
		"older than 30":     {`UPDATE sparkwing_schema_version SET version=29`, []string{"version 29 is older", "this build cannot upgrade it", "back up the store"}},
		"newer than binary": {fmt.Sprintf(`UPDATE sparkwing_schema_version SET version=%d`, store.ExpectedSchemaVersion()+1), []string{fmt.Sprintf("version %d is newer", store.ExpectedSchemaVersion()+1), "upgrade the installed CLI (`sparkwing update`)"}},
	} {
		t.Run(name, func(t *testing.T) {
			target := storetest.New(t)
			schema30Store(t, target)
			location := target.Path()
			dialect := store.DialectSQLite
			if location == "" {
				location, dialect = target.DSN(), store.DialectPostgres
			}
			mutate(t, dialect, location, tc.statement)
			st, err := target.TryOpen()
			if err == nil {
				_ = st.Close()
				t.Fatal("opened a store this binary must refuse")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q omits %q", err, want)
				}
			}
			if store.ExecRawForTest(t.Context(), dialect, location, `SELECT singleton FROM local_machine_admission`) == nil {
				t.Fatal("a refused store was upgraded")
			}
		})
	}
}

func TestPostgresSchemaUpgradeRunsOnceUnderConcurrentOpens(t *testing.T) {
	target := storetest.NewPostgres(t)
	schema30Store(t, target)
	const openers = 8
	errs := make([]error, openers)
	var wg sync.WaitGroup
	for i := range openers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, err := target.TryOpen()
			if err == nil {
				err = st.Close()
			}
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("opener %d: %v", i, err)
		}
	}
	var rows, version int
	if err := target.Open(t).DB().QueryRow(`SELECT COUNT(*), MAX(version) FROM sparkwing_schema_version`).Scan(&rows, &version); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || version != store.ExpectedSchemaVersion() {
		t.Fatalf("schema version rows %d at %d, want one at %d", rows, version, store.ExpectedSchemaVersion())
	}
}

func mutate(t *testing.T, dialect store.Dialect, location, statement string) {
	t.Helper()
	if err := store.ExecRawForTest(t.Context(), dialect, location, statement); err != nil {
		t.Fatal(err)
	}
}

// safety: column order counts, because a migration that adds a column mid-table
// leaves upgraded stores unlike fresh ones.
func schemaShape(t *testing.T, st *store.Store) string {
	t.Helper()
	queries := []string{
		`SELECT m.name || ' ' || f.id || ' ' || f.seq || ' ' || f."table" || ' ' || f."from" || ' ' || f."to" || ' ' || f.on_update || ' ' || f.on_delete FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f WHERE m.type='table' ORDER BY m.name,f.id,f.seq`,
		`SELECT m.name || '.' || p.cid || '.' || p.name || '.' || p.type || '.' || p."notnull" || '.' || COALESCE(p.dflt_value, '') FROM sqlite_master m JOIN pragma_table_xinfo(m.name) p WHERE m.type = 'table' ORDER BY m.name, p.cid`,
		`SELECT m.name || '.' || p."table" || '.' || p."from" || '.' || p."to" || '.' || p.on_delete FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) p WHERE m.type='table' ORDER BY 1`,
		`SELECT type || ' ' || name || ' ' || tbl_name FROM sqlite_master WHERE type <> 'table' AND name NOT LIKE 'sqlite_%' ORDER BY type, name`,
		`SELECT name || ' ' || sql FROM sqlite_master WHERE type IN ('view','trigger') ORDER BY name`,
	}
	if st.Dialect() == store.DialectPostgres {
		// safety: fixture downgrades leave dropped-column ordinal gaps in Postgres; compare visible column order.
		queries = []string{
			`SELECT table_name || '.' || row_number() OVER (PARTITION BY table_name ORDER BY ordinal_position) || '.' || column_name || '.' || data_type || '.' || is_nullable || '.' || COALESCE(column_default, '') || '.' || COALESCE(generation_expression, '') FROM information_schema.columns WHERE table_schema = current_schema() ORDER BY table_name, ordinal_position`,
			`SELECT conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = current_schema()::regnamespace ORDER BY 1`,
			`SELECT indexname || ' ' || tablename FROM pg_indexes WHERE schemaname = current_schema() ORDER BY 1`,
			`SELECT table_name || ' ' || view_definition FROM information_schema.views WHERE table_schema = current_schema() ORDER BY 1`,
			`SELECT event_object_table || ' ' || trigger_name || ' ' || event_manipulation FROM information_schema.triggers WHERE trigger_schema = current_schema() ORDER BY 1`,
		}
	}
	var out []string
	for _, q := range queries {
		rows, err := st.DB().Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out = append(out, line)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return strings.Join(out, "\n")
}

func shapeDiff(a, b string) string {
	left, right := strings.Split(a, "\n"), strings.Split(b, "\n")
	seen := map[string]int{}
	for _, l := range right {
		seen[l]++
	}
	var out []string
	for _, l := range left {
		if seen[l] > 0 {
			seen[l]--
			continue
		}
		out = append(out, "upgraded only: "+l)
	}
	for l, n := range seen {
		for range n {
			out = append(out, "fresh only: "+l)
		}
	}
	return strings.Join(out, "\n")
}

func dropActionsSchema(t *testing.T, st *store.Store) {
	t.Helper()
	for _, table := range []string{"github_actions_dispatches", "github_actions_approvals"} {
		if _, err := st.DB().Exec(`DROP TABLE ` + table); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSchemaUpgradeAddsActionsWithoutLosingConfiguration(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	addSchema35BuildTrust(t, st)
	if _, err := st.DB().Exec(`INSERT INTO teams(name,created_at,updated_at) VALUES('kept',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO secrets(team,name,value,principal,created_at,updated_at) VALUES('kept','TOKEN','sealed-configuration','fixture',1,1)`); err != nil {
		t.Fatal(err)
	}
	dropActionsSchema(t, st)
	if _, err := st.DB().Exec(`UPDATE sparkwing_schema_version SET version=34,baseline_digest='187573d27274e9bf1796a84d502b39ac9e8c0cb7730e41143a1e4f586d5a6012'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	var secret string
	if err := upgraded.DB().QueryRow(`SELECT value FROM secrets WHERE team='kept' AND name='TOKEN'`).Scan(&secret); err != nil || secret != "sealed-configuration" {
		t.Fatalf("configured secret changed: %v", err)
	}
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("upgrade shape: %s", shapeDiff(a, b))
	}
}

func TestSchemaUpgrade36PreservesActionsRows(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	addSchema35BuildTrust(t, st)
	dropActionsSchema(t, st)
	store.InstallSchema35ActionsForTest(t, st)
	for _, statement := range []string{
		`INSERT INTO teams(name,created_at,updated_at) VALUES('kept',1,1)`,
		`INSERT INTO secrets(team,name,value,principal,created_at,updated_at) VALUES('kept','TOKEN','sealed-configuration','fixture',1,1)`,
		`INSERT INTO github_app_installations(installation_id,team,account_id,account_login,account_type,created_at,updated_at) VALUES(41,'kept',7,'acme','Organization',1,1)`,
		`INSERT INTO github_runner_bindings(team,repository_id,repository_owner_id,repository,created_at,repo_key,installation_id) VALUES('kept',42,7,'acme/repo',1,'gh:42',41)`,
		`INSERT INTO github_actions_approvals VALUES('kept',42,'.github/workflows/ci.yaml','ubuntu-latest','refs/heads/main','approval')`,
		`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days) VALUES('kept','run',1,'ci','pending',X'7b7d','hash',1,'gh:42','controller','execute','owner',1,'standard',7)`,
		`INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES('kept','run','job','pending',1,X'7b7d',X'7b7d')`,
		`INSERT INTO github_actions_dispatches VALUES('receipt','kept','run','job',1,2,'approval',41,42,7,'acme/repo','.github/workflows/ci.yaml','refs/heads/main','revision','ubuntu-latest','policy','accepted','kept reason',12,'provider-run','2',1)`,
		`UPDATE sparkwing_schema_version SET version=35,baseline_digest='4d4bc4dc64181ee22e7d1bc02925b4587dde2395469658c9b06b6c6ee59a81a2'`,
	} {
		if st.Dialect() == store.DialectPostgres {
			statement = strings.ReplaceAll(statement, "X'7b7d'", "decode('7b7d','hex')")
		}
		if _, err := st.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	columnsBeforeUpgrade := func(table string) string {
		t.Helper()
		rows, err := st.DB().Query("SELECT * FROM " + table + " WHERE 1=0")
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err := errors.Join(err, rows.Close()); err != nil {
			t.Fatal(err)
		}
		return strings.Join(columns, ",")
	}
	queries := []string{
		`SELECT * FROM teams ORDER BY name`, `SELECT * FROM secrets ORDER BY name`,
		`SELECT * FROM github_app_installations ORDER BY installation_id`, `SELECT * FROM github_runner_bindings ORDER BY repository_id`,
		`SELECT * FROM github_actions_approvals ORDER BY approval_id`, `SELECT * FROM github_actions_dispatches ORDER BY receipt`,
		`SELECT ` + columnsBeforeUpgrade("runs") + ` FROM runs ORDER BY id`, `SELECT ` + columnsBeforeUpgrade("nodes") + ` FROM nodes ORDER BY node_id`,
	}
	before := snapshotRows(t, st, queries)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	if after := snapshotRows(t, upgraded, queries); before != after {
		t.Fatalf("upgrade changed rows:\nbefore %s\nafter %s", before, after)
	}
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("upgrade shape: %s", shapeDiff(a, b))
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := target.Open(t)
	if after := snapshotRows(t, reopened, queries); before != after {
		t.Fatal("reopen changed preserved rows")
	}
}

func snapshotRows(t *testing.T, st *store.Store, queries []string) string {
	t.Helper()
	var out strings.Builder
	for _, query := range queries {
		rows, err := st.DB().Query(query)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(cols))
			pointers := make([]any, len(cols))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			var stable []any
			for i, col := range cols {
				if col != "group_wait_started_at" {
					stable = append(stable, values[i])
				}
			}
			fmt.Fprintln(&out, stable)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

func TestSchemaUpgradeAddsGroupWaitClockToVersion37(t *testing.T) {
	target := storetest.New(t)
	f := newStoreRecoveryFixtureAt(t, false, target)
	before, err := f.tenant.ReadNode(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}
	store.DropRunEventSchemaForTest(t, f.s)
	for _, statement := range []string{`ALTER TABLE nodes DROP COLUMN group_wait_started_at`, `UPDATE sparkwing_schema_version SET version=37,baseline_digest='7da3f341c2c5b6cc6fd60afb1a881979dfc5b64e79589a551522c655b5099e64'`} {
		if _, err := f.s.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.s = target.Open(t, store.WithPolicies(sealStorePolicies))
	f.tenant, err = f.s.ForTeam(t.Context(), f.tenant.Team())
	if err != nil {
		t.Fatal(err)
	}
	after, err := f.tenant.ReadNode(t.Context(), f.ref)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("schema 37 job changed: before=%+v after=%+v err=%v", before, after, err)
	}
	var clocks int
	if err := f.s.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM nodes WHERE group_wait_started_at IS NOT NULL`).Scan(&clocks); err != nil || clocks != 0 {
		t.Fatalf("upgrade invented wait clocks: count=%d err=%v", clocks, err)
	}
}

func TestSchemaUpgradeAddsRunEventTablesToVersion38(t *testing.T) {
	target := storetest.New(t)
	f := newStoreRecoveryFixtureAt(t, false, target)
	store.DropRunEventSchemaForTest(t, f.s)
	if _, err := f.s.DB().ExecContext(t.Context(), `UPDATE sparkwing_schema_version SET version=38,baseline_digest='d7d89dd6049c6139e01bae0a845983414393d5b7c622a2172c60fa1292e5d7da'`); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.s = target.Open(t, store.WithPolicies(sealStorePolicies))
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, f.s), schemaShape(t, fresh); a != b {
		t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
	}
	team, run := string(f.tenant.Team()), string(f.ref.RunID)
	for _, statement := range []string{
		`INSERT INTO run_event_subscriptions(team,id,url,event_types,secret,created_principal,created_at,updated_at) VALUES ('` + team + `','sub_a','https://hooks.example/a','["run.finished"]','sealed','admin',1,1)`,
		`INSERT INTO run_event_subscriptions(team,id,url,event_types,secret,created_principal,created_at,updated_at) VALUES ('` + team + `','sub_b','https://hooks.example/b','["run.finished"]','sealed','admin',1,1)`,
		`INSERT INTO run_event_deliveries(team,subscription_id,event_id,run_id,event_type,body,state,next_at,deadline_at,created_at) VALUES ('` + team + `','sub_a','` + run + `/2','` + run + `','dev.sparkwing.run.finished.v1',X'7b7d','pending',1,2,1)`,
		`INSERT INTO run_event_deliveries(team,subscription_id,event_id,run_id,event_type,body,state,next_at,deadline_at,created_at) VALUES ('` + team + `','sub_b','` + run + `/2','` + run + `','dev.sparkwing.run.finished.v1',X'7b7d','pending',1,2,1)`,
	} {
		if _, err := f.s.DB().ExecContext(t.Context(), blobLiteral(f.s, statement)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.DB().ExecContext(t.Context(), blobLiteral(f.s, `INSERT INTO run_event_deliveries(team,subscription_id,event_id,run_id,event_type,body,state,next_at,deadline_at,created_at) VALUES ('`+team+`','sub_a','x/1','`+run+`','t',X'7b7d','lost',1,2,1)`)); err == nil {
		t.Fatal("delivery accepted an unknown state")
	}
	count := func() int {
		var n int
		if err := f.s.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM run_event_deliveries`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := f.s.DB().ExecContext(t.Context(), `DELETE FROM run_event_subscriptions WHERE id='sub_a'`); err != nil || count() != 1 {
		t.Fatalf("subscription delete left %d deliveries, err=%v", count(), err)
	}
	if _, err := f.s.DB().ExecContext(t.Context(), `DELETE FROM runs WHERE id='`+run+`'`); err != nil || count() != 0 {
		t.Fatalf("run delete left %d deliveries, err=%v", count(), err)
	}
}

func blobLiteral(st *store.Store, statement string) string {
	if st.Dialect() == store.DialectPostgres {
		return strings.ReplaceAll(statement, "X'7b7d'", "decode('7b7d','hex')")
	}
	return statement
}

func TestSchema50UpgradesExistingOwnerRuns(t *testing.T) {
	for _, version := range []int{49, 48, 47, 46} {
		t.Run(fmt.Sprintf("from_%d", version), func(t *testing.T) {
			checkSchema50OwnerRevisions(t, version)
		})
	}
}

func checkSchema50OwnerRevisions(t *testing.T, version int) {
	t.Helper()
	target := storetest.New(t)
	st := target.Open(t)
	var digest string
	switch version {
	case 49:
		store.RewindToSchema49ForTest(t, st)
		digest = "4d232881c3f211d61fa66fcccb232aa57a6503b563c5aff07dc53c8f5c102b32"
	case 48:
		store.RewindToSchema49ForTest(t, st)
		digest = "183f78599d773e6c6f2f65f1faf2c5c59f3ae96ac67d59aadb803d218fe6c336"
	case 47:
		store.RewindToSchema47ForTest(t, st)
		digest = "750cd7cf8694201ddbd7b6f1dd9f8aa2f45d00ddbd0a28ca3c8df40d8aa931d1"
	case 46:
		store.RewindToSchema47ForTest(t, st)
		if _, err := st.DB().Exec(`ALTER TABLE runs DROP COLUMN claim_spec_json`); err != nil {
			t.Fatal(err)
		}
		digest = "f6fda0e94572855088d83073dac64448df85244b994a9d43e35eaf040b955e35"
	}
	if _, err := teststore.Exec(t.Context(), st, `UPDATE sparkwing_schema_version SET version=?, baseline_digest=?`, version, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(t.Context(), storetest.Rebind(st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days) VALUES ('default','run',1,'ci','running',?,'request',1,'repo','host','execute','account',1,'r30',30)`), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := teststore.Exec(t.Context(), st, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json) VALUES ('default','run','job','pending',?,?)`, []byte(`{}`), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	fresh := storetest.New(t).Open(t)
	if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
		t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
	}
	if a, b := schemaStamp(t, upgraded), schemaStamp(t, fresh); a != b {
		t.Fatalf("upgraded stamp %q, fresh %q", a, b)
	}
	if upgraded.Dialect() == store.DialectPostgres {
		var absent bool
		if err := upgraded.DB().QueryRow(`SELECT to_regclass('run_revisions') IS NULL AND to_regclass('node_revisions') IS NULL AND to_regclass('idx_node_revisions_revision') IS NULL`).Scan(&absent); err != nil || !absent {
			t.Fatalf("revision objects must be absent on PostgreSQL: %v", err)
		}
		return
	}
	tenant := teststore.ForTeam(t, upgraded, store.DefaultTeam)
	var before, after int64
	query := storetest.Rebind(upgraded, `SELECT revision FROM run_revisions WHERE team=? AND run_id=?`)
	if err := upgraded.DB().QueryRow(query, tenant.Team(), "run").Scan(&before); err != nil || before != 0 {
		t.Fatalf("initial revision %d, want 0: %v", before, err)
	}
	if _, err := upgraded.DB().Exec(`UPDATE nodes SET ready_at=2 WHERE team='default' AND run_id='run' AND node_id='job'`); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.DB().QueryRow(query, tenant.Team(), "run").Scan(&after); err != nil || after <= before {
		t.Fatalf("revision %d after ready write, before %d: %v", after, before, err)
	}
}

func TestSchema54BackfillsOnlyListInputs(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	run := store.Run{}
	run.ID, run.Pipeline, run.Status = "attempt", "build", "pending"
	if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, run); err != nil {
		t.Fatal(err)
	}
	for i := range 130 {
		run.ID = fmt.Sprintf("historical-%03d", i)
		if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, run); err != nil {
			t.Fatal(err)
		}
	}
	request := []byte(`{"run_id":"original","request":{"team":"default","pipeline":"build","agent":"builder","requested_args":{"private":"\u0000"},"git":{"ref":"main","sha":"abc","repository":{"key":"gh:1","display":"https://example.com/repo?private=1"}}}}`)
	lineage := []byte(`{"parent_run_id":"parent","root_run_id":"root","retry_of":"original","retry_reason":"retest","retry":{"results":{"job":"` + strings.Repeat("x", 128<<10) + `"}}}`)
	store.RewindToSchema54ForTest(t, st)
	if _, err := st.DB().Exec(storetest.Rebind(st, `UPDATE runs SET request_json=?,lineage_json=? WHERE id='attempt'`), request, lineage); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"UPDATE runs SET request_json=? WHERE team='default' AND id='historical-000'",
		"UPDATE runs SET lineage_json=? WHERE team='default' AND id='historical-129'",
	} {
		if _, err := st.DB().Exec(storetest.Rebind(st, query), []byte("{")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB().Exec(storetest.Rebind(st, `UPDATE sparkwing_schema_version SET version=54,baseline_digest=?`), store.SchemaDigestForTest(54)); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := target.Open(t)
	var total, filled int
	if err := upgraded.DB().QueryRow("SELECT COUNT(*),COUNT(list_inputs_json) FROM runs").Scan(&total, &filled); err != nil || total != 131 || filled != total-2 {
		t.Fatalf("upgraded %d of %d runs: %v", filled, total, err)
	}
	for _, id := range []string{"historical-000", "historical-129"} {
		var corrupt []byte
		if err := upgraded.DB().QueryRow(storetest.Rebind(upgraded, "SELECT list_inputs_json FROM runs WHERE team='default' AND id=?"), id).Scan(&corrupt); err != nil || corrupt != nil {
			t.Fatalf("corrupt run %s has listing inputs %q: %v", id, corrupt, err)
		}
	}
	var raw []byte
	if err := upgraded.DB().QueryRow(`SELECT list_inputs_json FROM runs WHERE team='default' AND id='attempt'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var inputs runspec.ListInputs
	if err := json.Unmarshal(raw, &inputs); err != nil {
		t.Fatal(err)
	}
	if len(raw) > 1024 || strings.Contains(string(raw), "private") || inputs.RunID != "original" || inputs.Request.Agent != "builder" ||
		inputs.Request.Git.Ref != "main" || inputs.Lineage.ParentRunID != "parent" || inputs.Lineage.RetryOf != "original" || inputs.Lineage.RetryReason != "retest" {
		t.Fatalf("upgraded listing inputs: %d bytes, %+v", len(raw), inputs)
	}
}

func TestSchema58UpgradesRunConcurrency(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		retirementSourceStore(t, target, 58)
		upgraded := target.Open(t)
		if _, err := upgraded.DB().ExecContext(t.Context(), "SELECT concurrency_repository, concurrency_ref FROM runs LIMIT 0"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(tableIndexes(t, upgraded, "runs"), "idx_runs_active_concurrency") {
			t.Fatal("missing active concurrency index after upgrade")
		}
	})
}
