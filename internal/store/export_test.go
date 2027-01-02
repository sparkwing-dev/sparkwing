package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// DB exposes the store's own pool to this package's tests.
func (s *Store) DB() *sql.DB { return s.db }

// ErrClaimCapacityUnavailableForTest distinguishes a full group from other claim refusals.
var ErrClaimCapacityUnavailableForTest = errClaimCapacityUnavailable

// SetTestClock overrides the store clock until the test ends.
func (s *Store) SetTestClock(t testing.TB, clock func() time.Time) {
	original, pinned := s.clock, s.pinnedClock
	t.Cleanup(func() { s.clock, s.pinnedClock = original, pinned })
	s.clock, s.pinnedClock = clock, s.now
}

// WithTestWallClock injects wall time without bypassing the production clock floor.
func WithTestWallClock(clock func() time.Time) Option {
	return Option{apply: func(s *Store) {
		s.clock, s.pinnedClock, s.wallClock = nil, nil, clock
	}}
}

// SetTestBusyTimeout makes every SQLite store this process opens use ms as
// its busy_timeout until the test ends.
func SetTestBusyTimeout(t testing.TB, ms int) {
	original := busyTimeoutMS
	t.Cleanup(func() { busyTimeoutMS = original })
	busyTimeoutMS = ms
}

// TestOnlySeedGitHubInstallation binds an installation with no webhook or connect authority.
func (t *Tenant) TestOnlySeedGitHubInstallation(ctx context.Context, in GitHubAppInstallation, now time.Time) (GitHubAppInstallation, error) {
	var out GitHubAppInstallation
	err := t.s.inTx(ctx, func(tx *storeTx) error {
		var err error
		out, err = t.bindGitHubInstallationTx(ctx, tx, in, now)
		return err
	})
	return out, err
}

// TestOnlyCreateTeam registers a team with no account and no tombstone check.
func (o *Operator) TestOnlyCreateTeam(ctx context.Context, team Team) error {
	team = NormalizeTeam(team)
	if team == "" {
		return ErrNoTeam
	}
	return o.s.inTx(ctx, func(tx *storeTx) error { return registerTeamTx(ctx, tx, team) })
}

// CloudSizeLabelSQL exposes the claim query's size-label rule to the dialect parity test.
var CloudSizeLabelSQL = cloudSizeLabelSQL

// TestOnlySeedSealedRun inserts a successful executed run with a sealed
// provenance, options and submitted environment names, bypassing intake.
func (t *Tenant) TestOnlySeedSealedRun(ctx context.Context, id, pipeline string, repo runspec.RepoKey, sha string, provenance runspec.Provenance, options runspec.Options, finished time.Time, env ...string) error {
	request := runspec.Request{Pipeline: pipeline, Git: runspec.Git{SHA: sha, Repository: runspec.Repository{Key: repo}}, Options: options, Env: runspec.EnvSnapshot{Names: env}}
	body, err := json.Marshal(runspec.SealedRequest{Version: 1, Request: request, Provenance: provenance, ProofEligible: request.ProofEligible()})
	if err != nil {
		return err
	}
	return t.s.inTx(ctx, func(tx *storeTx) error {
		_, err := tx.execContext(ctx, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,git_sha,provenance_sha,repo_key,dispatch,intake_mode,created_subject_kind,created_principal,created_at,started_at,finished_at,log_retention_class,log_retention_days)
			SELECT ?,?,COALESCE(MAX(number),0)+1,?,'success',?,?,1,?,?,?,'host','execute','account','fixture',?,?,?,'r30',30 FROM runs WHERE team=?`,
			t.team, id, pipeline, body, id, sha, provenance.SHA(), string(repo), finished.UnixNano(), finished.UnixNano(), finished.UnixNano(), t.team)
		return err
	})
}

// TestOnlySeedNode inserts a finished node with outcome into an existing run,
// recording whether it ran on a trusted host.
func (t *Tenant) TestOnlySeedNode(ctx context.Context, runID, nodeID, outcome string, trustedHost bool) error {
	return t.s.inTx(ctx, func(tx *storeTx) error {
		_, err := tx.execContext(ctx, `INSERT INTO nodes(team,run_id,node_id,status,outcome,finished_at,spec_json,execution_json,trusted_host) VALUES (?,?,?,'done',?,1,?,?,?)`,
			t.team, runID, nodeID, outcome, []byte(`{"id":"`+nodeID+`"}`), []byte(`{}`), boolInt(trustedHost))
		return err
	})
}

// ExecRawForTest runs statement against the database without opening it as a
// store, so the store's own open cannot upgrade or refuse it first.
func ExecRawForTest(ctx context.Context, dialect Dialect, target, statement string) (err error) {
	db, err := rawDBForTest(dialect, target)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	_, err = db.ExecContext(ctx, statement)
	return err
}

func rawDBForTest(dialect Dialect, target string) (*sql.DB, error) {
	if dialect == DialectPostgres {
		cfg, err := postgresConfig(target)
		if err != nil {
			return nil, err
		}
		return stdlib.OpenDB(*cfg), nil
	}
	return sql.Open("sqlite", sqliteDSN(target))
}

func InstallSchema35ActionsForTest(t testing.TB, s *Store) {
	t.Helper()
	for _, ddl := range schema35ActionsStatements {
		translated, err := translateSchema(ddl, s.dialect)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(translated); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	schema43InvitationEmailLog     = "CREATE TABLE invitation_email_log (\n    address TEXT NOT NULL,\n    sent_at BIGINT NOT NULL,\n    inviter TEXT NOT NULL DEFAULT ''\n);\n\n"
	schema43InvitationEmailIndexes = "CREATE INDEX idx_invitation_email_log_address ON invitation_email_log(address, sent_at);\n\n" +
		"CREATE INDEX idx_invitation_email_log_inviter ON invitation_email_log(inviter, sent_at);\n\n"
	limitEventsTable = "CREATE TABLE limit_events (\n    kind TEXT NOT NULL CHECK (kind <> ''),\n    digest TEXT NOT NULL CHECK (length(digest) = 64),\n    at BIGINT NOT NULL\n);\n\n"
	limitEventsIndex = "CREATE INDEX idx_limit_events_key ON limit_events(kind, digest, at);\n\n"
)

var schema48ReplacedRunIndexes = [][2]string{
	{`CREATE INDEX idx_runs_pipeline ON runs(team,pipeline,(COALESCE(started_at,0)),id)`, `CREATE INDEX idx_runs_pipeline ON runs(team,pipeline, started_at DESC)`},
	{`CREATE INDEX idx_runs_branch_started ON runs(team,git_branch,(COALESCE(started_at,0)),id)`, `CREATE INDEX idx_runs_branch_started ON runs(team,git_branch, started_at DESC)`},
}

const (
	schema45LiveChildIndex = "-- The parent-cancellation sweep reads only live child runs, not retained history.\n" +
		"CREATE INDEX idx_runs_live_children ON runs(team,id) WHERE parent_run_id <> '' AND status IN ('pending','running');\n"
	schema46RunIndexes = "-- The once-a-second controller, reaper, activity and child-cancellation reads find live runs here, not in retained history.\n" +
		"CREATE INDEX idx_runs_live ON runs(team,id) WHERE status IN ('pending','running');\n\n" +
		"-- The run-list page walks this index in number order and tests its status, SHA, parent and time filters from the entry,\n" +
		"-- reading a run row only for a match; on SQLite each row stores about 22 KB of request and spec before these columns.\n" +
		"-- safety: every column is bounded, so no run admissible to the older indexes can exceed a PostgreSQL B-tree entry.\n" +
		"CREATE INDEX idx_runs_list_filter ON runs(team,number,status,git_sha,parent_run_id,started_at,finished_at);\n"
)

// safety: the stale-column comment marks the runs columns the schema 51 upgrade copies into run_event_counters.
const staleRunEventColumnsComment = "    -- Stale since schema 51: these feed only the upgrade into run_event_counters and must not be read.\n"

// safety: retirementSchemaDDL is the DDL the run retirement upgrade appends: marks, pins and the indexes retirement
// reads.
const retirementSchemaDDL = "CREATE TABLE run_retirements (\n" +
	"    team TEXT NOT NULL REFERENCES teams(name),\n" +
	"    run_id TEXT NOT NULL,\n" +
	"    reason TEXT NOT NULL CHECK(reason <> ''),\n" +
	"    marked_at BIGINT NOT NULL,\n" +
	"    attempts BIGINT NOT NULL DEFAULT 0 CHECK(attempts >= 0),\n" +
	"    next_at BIGINT NOT NULL,\n" +
	"    PRIMARY KEY(team,run_id)\n" +
	");\n" +
	"CREATE INDEX idx_run_retirements_due ON run_retirements(next_at,team,run_id);\n" +
	"CREATE INDEX idx_runs_team_finished ON runs(team,finished_at,id) WHERE finished_at IS NOT NULL;\n" +
	"CREATE INDEX idx_source_uploads_bound_run ON source_uploads(team,bound_run_id) WHERE bound_run_id IS NOT NULL;\n" +
	"CREATE INDEX idx_blob_records_run ON blob_records(team,run_id) WHERE run_id IS NOT NULL;\n" +
	"CREATE INDEX idx_blob_receipts_run ON blob_receipts(team,run_id);\n" +
	"CREATE INDEX idx_cron_fires_run ON cron_fires(team,run_id) WHERE run_id IS NOT NULL;\n" +
	"CREATE INDEX idx_nodes_requirements_ref ON nodes(team,claim_requirements_ref) WHERE claim_requirements_ref IS NOT NULL;\n" +
	"CREATE INDEX idx_triggers_requirements_ref ON triggers(team,claim_requirements_ref) WHERE claim_requirements_ref IS NOT NULL;\n" +
	"CREATE TABLE run_pins (\n" +
	"    team TEXT NOT NULL REFERENCES teams(name),\n" +
	"    run_id TEXT NOT NULL,\n" +
	"    pinned_by TEXT NOT NULL,\n" +
	"    pinned_at BIGINT NOT NULL,\n" +
	"    PRIMARY KEY(team,run_id),\n" +
	"    FOREIGN KEY(team,run_id) REFERENCES runs(team,id) ON DELETE CASCADE\n" +
	");\n" +
	"CREATE INDEX idx_runs_branch_finished ON runs(team,git_branch,finished_at,id) WHERE finished_at IS NOT NULL;\n" +
	"CREATE INDEX idx_runs_parent ON runs(team,parent_run_id) WHERE parent_run_id IS NOT NULL AND parent_run_id <> '';\n" +
	"CREATE INDEX idx_runs_replay_of ON runs(team,replay_of_run_id) WHERE replay_of_run_id <> '';\n"

const unfinishedJobIndexDDL = "CREATE INDEX idx_nodes_run_unfinished ON nodes(team,run_id) WHERE status<>'done';\n"

const awardScheduleIndexDDL = "CREATE INDEX idx_nodes_award_schedule_pending ON nodes(team,run_id) WHERE (status='pending' AND (claimed_by IS NULL OR claimed_by='') AND ready_at IS NULL) OR (status<>'done' AND cancel_requested_at IS NOT NULL);\n"

// safety: capabilitySubjectIndexDDL is the index the schema 53 upgrade adds.
const capabilitySubjectIndexDDL = "\nCREATE INDEX idx_capabilities_subject_root ON capabilities(team,subject_kind,subject_id,created_at,prefix) WHERE parent_id IS NULL;\n"

const (
	schema56BlobDigestIndex   = `CREATE INDEX idx_blob_records_digest ON blob_records(team,digest)`
	schema56BlobManifestIndex = `CREATE INDEX idx_blob_records_manifest ON blob_records(team,manifest_digest)`
)

// safety: the digest proves the fixture is the shipped schema 52 DDL, without the capability subject index.
func schema52NeutralForTest(t testing.TB) string {
	t.Helper()
	if !strings.Contains(schemaNeutral, capabilitySubjectIndexDDL) {
		t.Fatal("schema lacks the capability subject index")
	}
	// safety: the schema 60 index sits inside the run list index block, so it goes before that block is matched.
	neutral := strings.Replace(schemaNeutral, codeNameIndex+";\n", "", 1)
	neutral = strings.NewReplacer(
		"    code_name TEXT NOT NULL DEFAULT '',\n    code_name_unknown TEXT NOT NULL DEFAULT '',\n", "",
		"    concurrency_repository TEXT NOT NULL DEFAULT '',\n    concurrency_ref TEXT NOT NULL DEFAULT '',\n", "",
		activeConcurrencyIndex+";\n\n", "",
		machineRunArrivalsDDL+";\n"+machineRunArrivalsIndex+";\n\n", "",
		"    list_inputs_json BLOB,\n", "",
		strings.Join(runListIndexes, ";\n")+";\n\n", "",
		strings.Join(runnerInventoryIndexes, ";\n")+";\n\n", "",
		capabilityRetentionIndex+";\n\n", "",
		capabilityRetentionPrefixIndex+";\n\n", "",
		blobDigestRepoIndex, schema56BlobDigestIndex,
		blobManifestRepoIndex, schema56BlobManifestIndex,
		"    compact_exchange_json BLOB,\n", "",
		"    compact_exchange_root TEXT NOT NULL DEFAULT '',\n", "",
		"    compact_exchange_seal BLOB,\n", "",
	).Replace(neutral)
	neutral = strings.Replace(neutral, unfinishedJobIndexDDL, "", 1)
	neutral = strings.Replace(neutral, awardScheduleIndexDDL, "", 1)
	neutral = strings.Replace(neutral, capabilitySubjectIndexDDL, "", 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != schema52Digest {
		t.Fatalf("schema 52 fixture digest %s", got)
	}
	return neutral
}

// safety: the digest proves the fixture is the shipped schema 51 DDL, without retirement marks, pins and their indexes.
func schema51NeutralForTest(t testing.TB) string {
	t.Helper()
	schema52 := schema52NeutralForTest(t)
	if !strings.Contains(schema52, retirementSchemaDDL) {
		t.Fatal("schema lacks the run retirement DDL")
	}
	neutral := strings.Replace(schema52, retirementSchemaDDL, "", 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != schema51Digest {
		t.Fatalf("schema 51 fixture digest %s", got)
	}
	return neutral
}

// safety: the digest proves the fixture is the shipped schema 50 DDL, which lacks the narrow event counter table.
func schema50NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral := strings.Replace(schema51NeutralForTest(t), runEventCountersTable+";\n\n", "", 1)
	neutral = strings.Replace(neutral, staleRunEventColumnsComment, "", 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != schema50Digest {
		t.Fatalf("schema 50 fixture digest %s", got)
	}
	return neutral
}

// safety: check the original schema 49 digest before deriving older fixtures from it.
func schema49NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral, _, ok := strings.Cut(schema50NeutralForTest(t), sqliteOwnerRevisionMarker)
	if !ok {
		t.Fatal("schema lacks the SQLite owner revisions block")
	}
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != schema49Digest {
		t.Fatalf("schema 49 fixture digest %s", got)
	}
	return neutral
}

// safety: the digest proves the fixture is the shipped schema 48 DDL, which lacks the schema 49 reaper indexes.
func schema48NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral := schema49NeutralForTest(t)
	for _, ddl := range schema49ReaperIndexes {
		neutral = strings.Replace(neutral, strings.Replace(ddl, " IF NOT EXISTS", "", 1)+";\n", "", 1)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != schema48Digest {
		t.Fatalf("schema 48 fixture digest %s", got)
	}
	return neutral
}

// Schema48DDLForTest returns the shipped schema 48 DDL and its version record.
func Schema48DDLForTest(t testing.TB, dialect Dialect) string {
	t.Helper()
	baseline, err := translateSchema(schema48NeutralForTest(t), dialect)
	if err != nil {
		t.Fatal(err)
	}
	return baseline + `
INSERT INTO sparkwing_schema_version(version,applied_at,baseline_digest)
VALUES(48,1,'` + schema48Digest + `');`
}

// safety: the digest proves the fixture is the shipped schema 47 DDL, which lacks the schema 48 claim context and
// run-list indexes and keeps the older pipeline and branch list indexes.
func schema47NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral := schema48NeutralForTest(t)
	for _, ddl := range schema48NewIndexes {
		neutral = strings.Replace(neutral, "\n"+ddl+";", "", 1)
	}
	for _, pair := range schema48ReplacedRunIndexes {
		neutral = strings.Replace(neutral, pair[0]+";", pair[1]+";", 1)
	}
	neutral = strings.TrimSuffix(neutral, "\n")
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != schema47Digest {
		t.Fatalf("schema 47 fixture digest %s", got)
	}
	return neutral
}

func schema46NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral := strings.Replace(schema47NeutralForTest(t), "    claim_spec_json BLOB,\n", "", 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != schema46Digest {
		t.Fatalf("schema 46 fixture digest %s", got)
	}
	return neutral
}

// safety: the digest proves the fixture is the shipped schema 45 DDL, which has the live child index in place of the
// live run and run-list filter indexes.
func schema45NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral := schema46NeutralForTest(t)
	if !strings.Contains(neutral, schema46RunIndexes) {
		t.Fatal("schema lacks the schema 46 run indexes")
	}
	neutral = strings.Replace(neutral, schema46RunIndexes, schema45LiveChildIndex, 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != "025d47af18db1982cc04438f2da81cfcf08d1c1a63f4e6aeb78de11f352a485e" {
		t.Fatalf("schema 45 fixture digest %s", got)
	}
	return neutral
}

// safety: the digest proves the fixture is the shipped schema 43 DDL, which keeps the invitation email log in place
// of limit_events.
func schema43NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral := schema45NeutralForTest(t)
	for _, ddl := range []string{limitEventsTable, limitEventsIndex, "CREATE INDEX idx_capabilities_recent_claim_observation ON capabilities(last_used_at) WHERE claim_observation_json IS NOT NULL;\n\n"} {
		if !strings.Contains(neutral, ddl) {
			t.Fatalf("schema lacks %q", ddl)
		}
		neutral = strings.Replace(neutral, ddl, "", 1)
	}
	neutral = strings.Replace(neutral, "CREATE TABLE signup_gate (", schema43InvitationEmailLog+"CREATE TABLE signup_gate (", 1)
	neutral = strings.Replace(neutral, "CREATE INDEX idx_triggers_team_created", schema43InvitationEmailIndexes+"CREATE INDEX idx_triggers_team_created", 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != "7fe46a7554104b26ea25bac28ab7a719513991ad4f42af62a9cf7d9260bfc000" {
		t.Fatalf("schema 43 fixture digest %s", got)
	}
	return neutral
}

// safety: the digest proves the fixture is the shipped schema 42 DDL, whose balance index lacks the payment mode.
func schema42NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral := strings.Replace(schema43NeutralForTest(t), "CREATE INDEX idx_credit_charges_team_mode_amount ON credit_charges(team, payment_mode, amount_micro);", "CREATE INDEX idx_credit_charges_team_amount ON credit_charges(team, amount_micro);", 1)
	neutral = strings.Replace(neutral, "CREATE INDEX idx_billing_awards_unsettled ON billing_awards(team) WHERE settled_at IS NULL;\n", "", 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != "0674849f24548cae23bd6c39f3634113014b66559f193af9522ed30a3dcb523d" {
		t.Fatalf("schema 42 fixture digest %s", got)
	}
	return neutral
}

// safety: the digest proves the fixture is the shipped schema 41 DDL, which lacks the invitation email inviter column.
func schema41NeutralForTest(t testing.TB) string {
	t.Helper()
	neutral := strings.Replace(schema42NeutralForTest(t), ",\n    inviter TEXT NOT NULL DEFAULT ''\n);", "\n);", 1)
	neutral = strings.Replace(neutral, "CREATE INDEX idx_invitation_email_log_inviter ON invitation_email_log(inviter, sent_at);\n\n", "", 1)
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != "1bcc048252e13edb35021084dd24ad1d7f7adf9eb9cd9ee5fbc291a0ef7df189" {
		t.Fatalf("schema 41 fixture digest %s", got)
	}
	return neutral
}

// Schema38NeutralForTest returns the shipped schema 38 text, which lacks the run event tables.
func Schema38NeutralForTest(t testing.TB) string {
	t.Helper()
	schema41 := schema41NeutralForTest(t)
	i := strings.Index(schema41, "\n\n-- safety: a subscription secret is sealed")
	if i < 0 {
		t.Fatal("schema lacks the run event block")
	}
	neutral := schema41[:i] + "\n"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != "d7d89dd6049c6139e01bae0a845983414393d5b7c622a2172c60fa1292e5d7da" {
		t.Fatalf("schema 38 fixture digest %s", got)
	}
	return neutral
}

// DropRunEventSchemaForTest returns a store to the schema 38 tables.
func DropRunEventSchemaForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema41ForTest(t, st)
	for _, table := range []string{"audit_privacy_migrations", "run_event_deliveries", "run_event_subscriptions"} {
		if _, err := st.DB().ExecContext(t.Context(), `DROP TABLE `+table); err != nil {
			t.Fatal(err)
		}
	}
}

// SeedInvitationEmailsForTest records n invitation emails the account sent at at, each to its own address.
func SeedInvitationEmailsForTest(t testing.TB, st *Store, accountID string, n int, at time.Time) {
	t.Helper()
	for i := range n {
		address := fmt.Sprintf("seed-%s-%d@example.com", accountID, i)
		for kind, key := range map[string]string{invitationEmailsPerAccount.kind: accountID, invitationEmailsPerRecipient.kind: address} {
			if _, err := st.exec(t.Context(), `INSERT INTO limit_events (kind, digest, at) VALUES (?, ?, ?)`,
				kind, limitKeyDigest(key), at.UTC().UnixNano()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func RewindToSchema58ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema59ForTest(t, st)
	for _, ddl := range []string{"DROP INDEX idx_runs_active_concurrency", "ALTER TABLE runs DROP COLUMN concurrency_ref", "ALTER TABLE runs DROP COLUMN concurrency_repository"} {
		if _, err := st.DB().ExecContext(t.Context(), ddl); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema59ForTest removes the code name columns added in schema 60.
func RewindToSchema59ForTest(t testing.TB, st *Store) {
	t.Helper()
	for _, ddl := range []string{"DROP INDEX IF EXISTS idx_runs_code_name", "ALTER TABLE runs DROP COLUMN code_name_unknown", "ALTER TABLE runs DROP COLUMN code_name"} {
		if _, err := st.DB().ExecContext(t.Context(), ddl); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema56ForTest restores the capability and blob indexes that preceded schema 57.
func RewindToSchema56ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema58ForTest(t, st)
	for _, statement := range []string{
		"DROP TABLE local_machine_run_arrivals",
		"DROP INDEX idx_capabilities_retention", "DROP INDEX idx_capabilities_retention_prefix",
		"DROP INDEX idx_blob_records_digest", schema56BlobDigestIndex,
		"DROP INDEX idx_blob_records_manifest", schema56BlobManifestIndex,
	} {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema55ForTest removes the runner inventory indexes added in schema 56.
func RewindToSchema55ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema56ForTest(t, st)
	for _, name := range []string{"idx_capabilities_runner_registration", "idx_eval_units_claimed_lease"} {
		if _, err := st.DB().ExecContext(t.Context(), "DROP INDEX "+name); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema54ForTest removes the run list projection added in schema 55.
func RewindToSchema54ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema55ForTest(t, st)
	if st.dialect == DialectSQLite {
		for _, name := range []string{"idx_runs_list_inputs", "idx_runs_list_pipeline_number", "idx_runs_list_branch_number", "idx_runs_list_pipeline_branch_number"} {
			if _, err := st.DB().ExecContext(t.Context(), "DROP INDEX "+name); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := st.DB().ExecContext(t.Context(), "ALTER TABLE runs DROP COLUMN list_inputs_json"); err != nil {
		t.Fatal(err)
	}
}

// RewindToSchema53ForTest reconstructs the schema 53 store shape.
func RewindToSchema53ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema54ForTest(t, st)
	for _, statement := range []string{
		`ALTER TABLE runs DROP COLUMN compact_exchange_json`,
		`ALTER TABLE runs DROP COLUMN compact_exchange_root`,
		`ALTER TABLE nodes DROP COLUMN compact_exchange_seal`,
	} {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB().ExecContext(t.Context(), `DROP INDEX idx_nodes_run_unfinished`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(t.Context(), `DROP INDEX idx_nodes_award_schedule_pending`); err != nil {
		t.Fatal(err)
	}
}

// RewindToSchema52ForTest returns a store to the schema 52 tables, before the capability subject index.
func RewindToSchema52ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema53ForTest(t, st)
	if _, err := st.DB().ExecContext(t.Context(), `DROP INDEX idx_capabilities_subject_root`); err != nil {
		t.Fatal(err)
	}
}

// RewindToSchema51ForTest returns a store to the schema 51 tables, before retirement marks, pins and their indexes.
func RewindToSchema51ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema52ForTest(t, st)
	for _, statement := range []string{
		`DROP INDEX idx_runs_replay_of`,
		`DROP INDEX idx_runs_parent`,
		`DROP INDEX idx_runs_branch_finished`,
		`DROP TABLE run_pins`,
		`DROP INDEX idx_triggers_requirements_ref`,
		`DROP INDEX idx_nodes_requirements_ref`,
		`DROP INDEX idx_cron_fires_run`,
		`DROP INDEX idx_blob_receipts_run`,
		`DROP INDEX idx_blob_records_run`,
		`DROP INDEX idx_source_uploads_bound_run`,
		`DROP INDEX idx_runs_team_finished`,
		`DROP INDEX idx_run_retirements_due`,
		`DROP TABLE run_retirements`,
	} {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema50ForTest returns a store to the schema 50 tables: schema 51 without the narrow event counter table.
func RewindToSchema50ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema51ForTest(t, st)
	if _, err := st.DB().ExecContext(t.Context(), "DROP TABLE run_event_counters"); err != nil {
		t.Fatal(err)
	}
}

// RewindToSchema49ForTest removes the SQLite owner revision tables, indexes and triggers.
func RewindToSchema49ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema50ForTest(t, st)
	schema49NeutralForTest(t)
	if st.dialect != DialectSQLite {
		return
	}
	for _, name := range strings.Fields("run_finished node_insert node_delete node_topology node_update attempt_insert attempt_delete attempt_update") {
		if _, err := st.DB().ExecContext(t.Context(), "DROP TRIGGER owner_snapshot_"+name); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		"DROP INDEX idx_runs_owner_snapshot_version",
		"DROP INDEX idx_nodes_owner_placement_wait",
		"DROP INDEX idx_nodes_owner_claimed_projection",
		"DROP TABLE node_revisions",
		"DROP TABLE run_revisions",
	} {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// SchemaTablesForTest returns the persisted table names, split by whether PostgreSQL stores them too.
func SchemaTablesForTest() (shared, sqliteOnly []string) {
	for _, table := range schemaTables {
		if table.SQLiteOnly {
			sqliteOnly = append(sqliteOnly, table.Name)
		} else {
			shared = append(shared, table.Name)
		}
	}
	return shared, sqliteOnly
}

// PostgresBaselineTablesForTest returns the tables the PostgreSQL baseline schema creates.
func PostgresBaselineTablesForTest() []string {
	var tables []string
	for _, match := range regexp.MustCompile(`(?m)^CREATE TABLE (\w+)`).FindAllStringSubmatch(schemaForDialect(schemaNeutral, DialectPostgres), -1) {
		tables = append(tables, match[1])
	}
	return tables
}

// RewindToSchema48ForTest returns a store to schema 48: without the schema 49 reaper indexes and, on SQLite, the
// queue counters.
func RewindToSchema48ForTest(t testing.TB, st *Store) {
	t.Helper()
	schema48NeutralForTest(t)
	RewindToSchema49ForTest(t, st)
	var statements []string
	if st.dialect == DialectSQLite {
		statements = append(statements,
			"DROP TRIGGER queue_node_insert", "DROP TRIGGER queue_node_delete", "DROP TRIGGER queue_node_update",
			"DROP TRIGGER queue_run_update", "DROP TRIGGER queue_run_delete",
			"DROP INDEX idx_nodes_due_queue", "DROP INDEX idx_runs_due_queue", "DROP TABLE queue_state_counts",
		)
	}
	for _, ddl := range schema49ReaperIndexes {
		statements = append(statements, "DROP INDEX "+strings.Fields(ddl)[5])
	}
	for _, statement := range statements {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema47ForTest returns a store to the schema 47 indexes: without the schema 48 claim context and run-list
// indexes, and with the older pipeline and branch list indexes.
func RewindToSchema47ForTest(t testing.TB, st *Store) {
	t.Helper()
	schema47NeutralForTest(t)
	RewindToSchema48ForTest(t, st)
	var statements []string
	for _, ddl := range schema48NewIndexes {
		statements = append(statements, "DROP INDEX "+strings.Fields(ddl)[2])
	}
	for _, pair := range schema48ReplacedRunIndexes {
		statements = append(statements, "DROP INDEX "+strings.Fields(pair[0])[2], pair[1])
	}
	for _, statement := range statements {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema45ForTest returns a store to the schema 45 run indexes: the live child index in place of the live
// run and run-list filter indexes.
func RewindToSchema45ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema47ForTest(t, st)
	for _, statement := range []string{
		`ALTER TABLE runs DROP COLUMN claim_spec_json`,
		`DROP INDEX idx_runs_list_filter`,
		`DROP INDEX idx_runs_live`,
		`CREATE INDEX idx_runs_live_children ON runs(team,id) WHERE parent_run_id <> '' AND status IN ('pending','running')`,
	} {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema43ForTest returns a store to the schema 43 tables: the invitation email log in place of limit_events.
func RewindToSchema43ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema45ForTest(t, st)
	statements := []string{`DROP INDEX idx_capabilities_recent_claim_observation`, `DROP TABLE limit_events`, strings.TrimSuffix(schema43InvitationEmailLog, ";\n\n")}
	statements = append(statements, strings.Split(strings.TrimSuffix(schema43InvitationEmailIndexes, ";\n\n"), ";\n\n")...)
	for _, statement := range statements {
		translated, err := translateSchema(statement, st.dialect)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().ExecContext(t.Context(), translated); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema42ForTest returns a store to the schema 42 tables, whose credit and billing award indexes predate
// schema 43.
func RewindToSchema42ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema43ForTest(t, st)
	for _, statement := range []string{
		`DROP INDEX idx_billing_awards_unsettled`,
		`DROP INDEX idx_credit_charges_team_mode_amount`,
		`CREATE INDEX idx_credit_charges_team_amount ON credit_charges(team, amount_micro)`,
	} {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// RewindToSchema41ForTest returns a store to the schema 41 tables.
func RewindToSchema41ForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema42ForTest(t, st)
	for _, statement := range []string{`DROP INDEX idx_invitation_email_log_inviter`, `ALTER TABLE invitation_email_log DROP COLUMN inviter`} {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// ClaimTeamInvitationForTest claims one daily team invitation for each key, in the order given, in one transaction
// at the store's clock. A refusal reports the count that refused it.
func (s *Store) ClaimTeamInvitationForTest(ctx context.Context, keys ...string) (used int, ok bool, err error) {
	claims := make([]limitClaim, len(keys))
	for i, key := range keys {
		claims[i] = limitClaim{teamInvitationsPerDay, key}
	}
	return s.claimLimitForTest(ctx, claims...)
}

// TeamInvitationLockForTest names the advisory lock a team invitation claim takes for key on PostgreSQL.
func TeamInvitationLockForTest(key string) string {
	return "limit:" + teamInvitationsPerDay.kind + ":" + limitKeyDigest(key)
}

// ClaimUndeclaredLimitForTest claims an event under a limit missing from the declared list.
func (s *Store) ClaimUndeclaredLimitForTest(ctx context.Context, key string) (used int, ok bool, err error) {
	return s.claimLimitForTest(ctx, limitClaim{windowLimit{kind: "undeclared", limit: 1, window: time.Hour}, key})
}

func (s *Store) claimLimitForTest(ctx context.Context, claims ...limitClaim) (used int, ok bool, err error) {
	err = s.inTx(ctx, func(tx *storeTx) error {
		_, refused, err := claimWindowLimitsTx(ctx, tx, claims...)
		if refused != nil {
			used = refused.usage.count
		}
		ok = err == nil && refused == nil
		return err
	})
	return used, ok, err
}

// InvitationEmailAccountLockForTest names the advisory lock an email claim takes for accountID on PostgreSQL.
func InvitationEmailAccountLockForTest(accountID string) string {
	return "limit:" + invitationEmailsPerAccount.kind + ":" + limitKeyDigest(accountID)
}

// WindowLimitKindsForTest lists the kind of every declared window limit.
func WindowLimitKindsForTest() []string {
	kinds := make([]string, len(windowLimits))
	for i, l := range windowLimits {
		kinds[i] = l.kind
	}
	return kinds
}

// SeedLimitEventsForTest records n events for key under kind at at.
func SeedLimitEventsForTest(t testing.TB, st *Store, kind, key string, n int, at time.Time) {
	t.Helper()
	for range n {
		if _, err := st.exec(t.Context(), `INSERT INTO limit_events (kind, digest, at) VALUES (?, ?, ?)`,
			kind, limitKeyDigest(key), at.UTC().UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
}

// PrepareSchema36ForTest preserves configured rows in the shipped pre-migration schema.
func PrepareSchema36ForTest(t testing.TB, st *Store) {
	t.Helper()
	const trust = `CREATE TABLE team_build_trust (
    team TEXT NOT NULL REFERENCES teams(name) PRIMARY KEY,
    trust_local_builds BIGINT NOT NULL DEFAULT 0 CHECK(trust_local_builds IN (0,1))
);

`
	neutral := strings.Replace(strings.Replace(Schema38NeutralForTest(t), "    group_wait_started_at BIGINT CHECK(group_wait_started_at IS NULL OR group_wait_started_at>0),\n", "", 1), "CREATE TABLE audit_events (", trust+"CREATE TABLE audit_events (", 1)
	// safety: the digest proves the fixture is the shipped DDL, including both direct team foreign keys.
	neutral = strings.Replace(neutral, "-- safety: account audit events precede team creation, so this operator table permits no team.\n"+trust, trust+"-- safety: account audit events precede team creation, so this operator table permits no team.\n", 1)
	const digest = "afbe14b512e2e182e9f8322685477a29ce5fe337a01faf0003856ca317d23f24"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(neutral))); got != digest {
		t.Fatalf("schema 36 fixture digest %s, want %s", got, digest)
	}

	DropRunEventSchemaForTest(t, st)
	for _, statement := range []string{`ALTER TABLE nodes DROP COLUMN group_wait_started_at`, trust, `UPDATE sparkwing_schema_version SET version=36,baseline_digest='afbe14b512e2e182e9f8322685477a29ce5fe337a01faf0003856ca317d23f24'`} {
		if _, err := st.DB().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// ExerciseOIDCScrubGuardForTest checks the temporary guard inside a rolled-back migration transaction.
func ExerciseOIDCScrubGuardForTest(t testing.TB, s *Store, check func(func(string, ...any) error)) {
	t.Helper()
	tx, err := s.beginTx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	if _, err := tx.execContext(context.Background(), `UPDATE audit_privacy_migrations SET completed=0 WHERE version=1`); err != nil {
		t.Fatal(err)
	}
	keyID, _, err := s.oidcAuditDigest("", "audience", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AsOperator().prepareOIDCScrub(context.Background(), tx, keyID); err != nil {
		t.Fatal(err)
	}
	if err := replaceAuditUpdateGuard(context.Background(), tx, oidcScrubAllowance(s.dialect)); err != nil {
		t.Fatal(err)
	}
	check(func(query string, args ...any) error {
		if _, err := tx.execContext(context.Background(), `SAVEPOINT probe`); err != nil {
			t.Fatal(err)
		}
		_, err := tx.execContext(context.Background(), query, args...)
		if _, rollbackErr := tx.execContext(context.Background(), `ROLLBACK TO SAVEPOINT probe`); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if _, releaseErr := tx.execContext(context.Background(), `RELEASE SAVEPOINT probe`); releaseErr != nil {
			t.Fatal(releaseErr)
		}
		return err
	})
}

// ExpiredUnitsForTest returns the reaper's candidates as team/run/node/kind, in the order it reaps them.
func (o *Operator) ExpiredUnitsForTest(ctx context.Context, limit int) ([]string, error) {
	units, err := o.expiredUnits(ctx, limit)
	out := make([]string, 0, len(units))
	for _, unit := range units {
		out = append(out, fmt.Sprintf("%s/%s/%s/%s", unit.team, unit.ref.RunID, unit.ref.NodeID, unit.kind))
	}
	return out, err
}

// ControllerRunsPageForTest returns one page of the runs ReconcileControllerRuns visits, as team/id, without
// reconciling them.
func (o *Operator) ControllerRunsPageForTest(ctx context.Context, after string, limit int) ([]string, error) {
	return teamIDsForTest(ctx, o.s, o.controllerRunsPage(), after, limit)
}

// UnawaitedChildrenForTest returns the child runs the reaper's sweep would cancel, as team/id, in sweep order.
func (o *Operator) UnawaitedChildrenForTest(ctx context.Context, limit int) ([]string, error) {
	return teamIDsForTest(ctx, o.s, `SELECT team,id FROM (`+o.unawaitedChildrenQuery()+`) AS sweep ORDER BY team,id`, limit)
}

func teamIDsForTest(ctx context.Context, s *Store, query string, args ...any) ([]string, error) {
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var team, id string
		if err := rows.Scan(&team, &id); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		out = append(out, team+"/"+id)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// LiveRunPlansForTest returns the plan of each once-a-second live-run read, keyed by name, under the store's own
// planner settings and statistics.
func LiveRunPlansForTest(t *testing.T, s *Store, team string) map[string]string {
	t.Helper()
	now := time.Now().UnixNano()
	reads := map[string]struct {
		query string
		args  []any
	}{
		"reconcile page":     {s.AsOperator().controllerRunsPage(), []any{"", 100}},
		"expired triggers":   {reaperCandidateSQL(s.dialect, reaperClockQuery+expiredTriggersQuery), []any{now}},
		"execution activity": {executionActivitySQL(s.dialect), []any{team, team, team, now, team, now, team, now, team, now, team}},
		"unawaited children": {s.AsOperator().unawaitedChildrenQuery(), []any{100}},
	}
	explain := `EXPLAIN QUERY PLAN `
	if s.dialect == DialectPostgres {
		explain = `EXPLAIN `
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	plans := map[string]string{}
	for name, read := range reads {
		plans[name] = explainLines(t, conn, explain+rewritePh(s.dialect, read.query), read.args...)
	}
	return plans
}

// RunPageIDPlansForTest returns the plan of the run page's id query for each named selection, under the store's own
// planner settings and statistics.
func RunPageIDPlansForTest(t *testing.T, s *Store, team string, queries map[string]RunPageQuery) map[string]string {
	t.Helper()
	explain := `EXPLAIN QUERY PLAN `
	if s.dialect == DialectPostgres {
		explain = `EXPLAIN `
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	plans := map[string]string{}
	for name, q := range queries {
		where, args := runPageWhere(s.dialect, q)
		args = append([]any{team, q.After, q.Through}, append(args, q.Limit+1)...)
		plans[name] = explainLines(t, conn, explain+rewritePh(s.dialect, runPageQuerySQL(s.dialect, q, where, "id")), args...)
	}
	return plans
}

// AnalyzeForTest refreshes planner statistics on the store's own connection, so its next plans use them.
func AnalyzeForTest(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.ExecContext(t.Context(), `ANALYZE`); err != nil {
		t.Fatal(err)
	}
}

// RunPageIDQueryForTest returns the run page id SQL the store sends for q.
func RunPageIDQueryForTest(s *Store, q RunPageQuery) string {
	where, _ := runPageWhere(s.dialect, q)
	return runPageQuerySQL(s.dialect, q, where, "id")
}

// AddNewerRunOnBranchForTest stores a run finished now beside id on its pipeline and branch, so id falls outside
// the keep floor.
func AddNewerRunOnBranchForTest(t *testing.T, s *Store, team Team, id string) {
	t.Helper()
	addNewerRunOnBranch(t, s, team, id)
}

// RetireExpiredRunsForTest marks every expired run and drives each to deletion, returning how many runs went.
func RetireExpiredRunsForTest(t *testing.T, s *Store) (int, error) {
	t.Helper()
	runs, _, err := retireExpiredRuns(t, s, nil)
	return runs, err
}

// RunKeepReasonsForTest lists why retention keeps a run.
func RunKeepReasonsForTest(t testing.TB, s *Store, team Team, id string) []string {
	t.Helper()
	var reasons []string
	if err := s.inTx(t.Context(), func(tx *storeTx) error {
		var err error
		reasons, err = runKeepReasonsTx(t.Context(), tx, team, id, tx.now(t.Context()))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return reasons
}

// SchemaDigestForTest returns the baseline digest of a shipped schema version this binary upgrades from.
func SchemaDigestForTest(version int) string {
	return map[int]string{46: schema46Digest, 47: schema47Digest, 48: schema48Digest, 49: schema49Digest, 50: schema50Digest, 51: schema51Digest, 52: schema52Digest, 53: schema53Digest, 54: schema54Digest, 55: schema55Digest, 56: schema56Digest, 57: schema57Digest, 58: schema58Digest, 59: schema59Digest}[version]
}

// RewindEventCountersForTest returns a store to schema 50: without retirement and the narrow counter table.
func RewindEventCountersForTest(t testing.TB, st *Store) {
	t.Helper()
	RewindToSchema50ForTest(t, st)
	if _, err := st.db.ExecContext(t.Context(), rewritePh(st.dialect, "UPDATE sparkwing_schema_version SET version=?,baseline_digest=?"), 50, schema50Digest); err != nil {
		t.Fatal(err)
	}
}

// RetirementMarkPageForTest and RetirementScanLimitForTest are how many runs one marking query and one marking pass
// for a team may read.
const (
	RetirementMarkPageForTest  = retireMarkPage
	RetirementScanLimitForTest = retireScanLimit
)

// RetirementCandidatesForTest runs one marking query for team from the start of its history, returning each run it
// read and whether the run was flagged as marked or kept.
func RetirementCandidatesForTest(ctx context.Context, st *Store, team Team, cutoff time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	err := st.inTx(ctx, func(tx *storeTx) error {
		rows, err := tx.queryContext(ctx, retentionCandidateSQL, team, int64(math.MinInt64), int64(math.MinInt64), int64(math.MinInt64), "", cutoff.UnixNano(), retireMarkPage)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var finished, skip int64
			if err := rows.Scan(&id, &finished, &skip); err != nil {
				return errors.Join(err, rows.Close())
			}
			out[id] = skip != 0
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	return out, err
}

// RetirementCursorForTest reports where the next marking pass for team resumes, and whether it starts over.
func RetirementCursorForTest(st *Store, team Team) (finished int64, id string, fromStart bool) {
	st.retirement.mu.Lock()
	defer st.retirement.mu.Unlock()
	at, ok := st.retirement.cursors[team]
	return at.finished, at.id, !ok
}

// RetirementCandidatePlanForTest runs one marking query for team from the keyset position after, under EXPLAIN
// ANALYZE on PostgreSQL, which reports the rows each scan read, and under EXPLAIN QUERY PLAN on SQLite.
func RetirementCandidatePlanForTest(t *testing.T, s *Store, team Team, afterFinished int64, afterID string, cutoff time.Time) string {
	t.Helper()
	explain := `EXPLAIN QUERY PLAN `
	if s.dialect == DialectPostgres {
		explain = `EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) `
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	return explainLines(t, conn, explain+rewritePh(s.dialect, retentionCandidateSQL), team, afterFinished, afterFinished, afterFinished, afterID, cutoff.UnixNano(), retireMarkPage)
}

// CheckOIDCAuditPrivacyForTest runs the startup check under a context the test controls.
func CheckOIDCAuditPrivacyForTest(ctx context.Context, st *Store) error {
	return st.AsOperator().checkOIDCAuditPrivacy(ctx)
}
