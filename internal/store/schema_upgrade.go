package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type schemaUpgrade struct {
	from               int
	release            string
	digest             string
	statements         []string
	postgresStatements []string
	backfill           func(context.Context, *storeTx) error
}

// safety: only a store at a listed version whose digest matches that release is changed; every step runs inside
// the open transaction, which holds the migrate advisory lock on PostgreSQL, so concurrent openers upgrade once.
// schema47Digest identifies a shipped schema 47 store, the baseline the schema 48 index upgrade starts from.
const schema47Digest = "750cd7cf8694201ddbd7b6f1dd9f8aa2f45d00ddbd0a28ca3c8df40d8aa931d1"

// safety: schema48Digest identifies a shipped schema 48 store; the schema 49 reaper index upgrade runs only from it.
const schema48Digest = "183f78599d773e6c6f2f65f1faf2c5c59f3ae96ac67d59aadb803d218fe6c336"

// safety: schema49Digest identifies the schema 49 baseline that precedes SQLite owner revisions.
const schema49Digest = "4d232881c3f211d61fa66fcccb232aa57a6503b563c5aff07dc53c8f5c102b32"

// safety: schema50Digest identifies a shipped schema 50 store; the event counter upgrade runs only from it.
const schema50Digest = "23db2a5f15a55f79c3431e7642aeddf40e0c3ef2bdbfb4d360b9ad26ab4fb7cd"

// safety: schema51Digest identifies a shipped schema 51 store; the run retirement upgrade runs only from it.
const schema51Digest = "7026bec654b60746d5356b9025ad1590c5085d97addff79650b902befb04f9e2"

// safety: schema52Digest identifies a shipped schema 52 store; the capability subject index upgrade runs only from it.
const schema52Digest = "d96919f21bbb83e5bd354a5ca20b0202fca7b2d875c837b5545e34fba935aa47"

const schema53Digest = "8f17ce321b9992a10b3e1c3c356af3ade9b682473f9eba86ce568b07d89cbbbf"

const schema54Digest = "c63784e491a768d4cb3b671f869beded9af81ec87ba18042f0230d97321e944b"

const schema55Digest = "558ce00781d4cb19dabc92c4976fcc96ceb741cdff81a32b9ac65359c4b7701e"

const schema56Digest = "da4df65e4836a031e78b903db92fc8b8d1b0debc3a8282a7e2491c7c76d1974c"

const schema57Digest = "db19e9d897bac15c489f166fc0c70ffbed282f77e764b4624604b9e7bffced5e"

const (
	schema58Digest         = "7d377ef3f474c4b8b2796c877675c41905220cedced92f7d3a73d025eb7ec4c5"
	activeConcurrencyIndex = `CREATE INDEX idx_runs_active_concurrency ON runs(team,concurrency_repository,pipeline,concurrency_ref,number DESC) WHERE concurrency_ref<>'' AND cancel_requested_at IS NULL AND finished_at IS NULL`
)

const (
	schema59Digest = "5ac3f68d0aee069af282ec0f6b1f80e44964803b47823223fe81e80b8dec777a"
	codeNameIndex  = `CREATE INDEX idx_runs_code_name ON runs(team,id,code_name,code_name_unknown)`
)

const machineRunArrivalsDDL = `CREATE TABLE local_machine_run_arrivals (
    run_id TEXT NOT NULL PRIMARY KEY CHECK(run_id <> ''),
    first_request BIGINT NOT NULL UNIQUE CHECK(first_request > 0),
    local_run_id TEXT REFERENCES runs(id) ON DELETE CASCADE
)`
const machineRunArrivalsIndex = `CREATE INDEX idx_machine_arrivals_local_run ON local_machine_run_arrivals(local_run_id) WHERE local_run_id IS NOT NULL`

const capabilityRetentionIndex = `CREATE INDEX idx_capabilities_retention ON capabilities((` + capabilityRetentionDeadlineSQL + `),prefix)`

const capabilityRetentionPrefixIndex = `CREATE INDEX idx_capabilities_retention_prefix ON capabilities(prefix,(` + capabilityRetentionDeadlineSQL + `))`

const (
	blobDigestRepoIndex   = `CREATE INDEX idx_blob_records_digest ON blob_records(team,digest,repo_key)`
	blobManifestRepoIndex = `CREATE INDEX idx_blob_records_manifest ON blob_records(team,manifest_digest,repo_key)`
)

var runnerInventoryIndexes = []string{
	`CREATE INDEX idx_capabilities_runner_registration ON capabilities(team,prefix) WHERE subject_kind='machine' AND audience='controller' AND bind_kind='none'`,
	`CREATE INDEX idx_eval_units_claimed_lease ON eval_units(team,lease_expires_at) WHERE status IN ('claimed','running')`,
}

var schemaUpgrades = []schemaUpgrade{
	{
		from: 30, release: "v0.69.2", digest: "d0f42d8e52dd4ce999ace44a3767b6302d87e54c3b79dd544dfc5cd1ff8c0cf4",
		statements: []string{`CREATE TABLE local_machine_admission (
    singleton BIGINT NOT NULL PRIMARY KEY CHECK(singleton=1),
    state_json BLOB NOT NULL
)`},
	},
	{
		from: 31, release: "schema 31", digest: "c09c6196b47e8c6561edd4f6274c105e5c8d00a8cbe9ec8925c5e0f23a68d236",
		statements: []string{`CREATE TABLE local_run_secrets (
    team TEXT NOT NULL REFERENCES teams(name),
    run_id TEXT NOT NULL,
    envelope TEXT NOT NULL,
    PRIMARY KEY(team,run_id),
    FOREIGN KEY(team,run_id) REFERENCES runs(team,id) ON DELETE CASCADE
)`},
	},
	{
		from: 32, release: "schema 32", digest: "8229dac48bd08544fb5b2cddfe2f9c9d0f0f3c41968eda4db1591aff9f247f61",
		statements: []string{`CREATE TABLE local_runner_instances (
    id TEXT NOT NULL PRIMARY KEY CHECK(id <> ''),
    capability_prefix TEXT NOT NULL UNIQUE REFERENCES capabilities(prefix) ON DELETE CASCADE,
    machine TEXT NOT NULL CHECK(machine <> ''),
    pid BIGINT NOT NULL CHECK(pid > 0),
    process_birth TEXT NOT NULL CHECK(process_birth <> ''),
    version TEXT NOT NULL CHECK(version <> ''),
    build_identity TEXT NOT NULL CHECK(build_identity <> ''),
    state TEXT NOT NULL CHECK(state IN ('registered','active','draining','stopped'))
)`, `CREATE UNIQUE INDEX idx_local_runner_active ON local_runner_instances(machine) WHERE state='active'`},
	},
	{
		from: 33, release: "schema 33", digest: "b4ac52448bafd4ea378d1ed2e1d9aec0c610d3a5e27df4a7a780c178f425a47b",
		statements: []string{`CREATE INDEX idx_runs_live_children ON runs(team,id) WHERE parent_run_id <> '' AND status IN ('pending','running')`},
	},
	{
		from: 34, release: "schema 34", digest: "187573d27274e9bf1796a84d502b39ac9e8c0cb7730e41143a1e4f586d5a6012",
		statements: schema35ActionsStatements,
	},
	{
		from: 35, release: "schema 35", digest: "4d4bc4dc64181ee22e7d1bc02925b4587dde2395469658c9b06b6c6ee59a81a2",
		statements: actionsTeamForeignKeyUpgrade(),
		postgresStatements: []string{
			`ALTER TABLE github_actions_approvals ADD CONSTRAINT github_actions_approvals_team_fkey FOREIGN KEY(team) REFERENCES teams(name)`,
			`ALTER TABLE github_actions_dispatches ADD CONSTRAINT github_actions_dispatches_team_fkey FOREIGN KEY(team) REFERENCES teams(name)`,
		},
	},
	{
		from: 36, release: "schema 36", digest: "afbe14b512e2e182e9f8322685477a29ce5fe337a01faf0003856ca317d23f24",
		statements: []string{`DROP TABLE team_build_trust`},
	},
	{from: 37, release: "schema 37", digest: "7da3f341c2c5b6cc6fd60afb1a881979dfc5b64e79589a551522c655b5099e64", statements: []string{`ALTER TABLE nodes ADD COLUMN group_wait_started_at BIGINT CHECK(group_wait_started_at IS NULL OR group_wait_started_at>0)`}},
	{from: 38, release: "schema 38", digest: "d7d89dd6049c6139e01bae0a845983414393d5b7c622a2172c60fa1292e5d7da", statements: schema39RunEventStatements},
	{from: 39, release: "schema 39", digest: "bd376ce39b5fdee54f286dd73111f3644264b8cc4cb864a887cd589436eae19b", statements: []string{`CREATE TABLE audit_privacy_migrations (version BIGINT NOT NULL PRIMARY KEY CHECK(version=1), completed BIGINT NOT NULL CHECK(completed IN (0,1)))`, `INSERT INTO audit_privacy_migrations(version,completed) VALUES (1,0)`}},
	{from: 40, release: "schema 40", digest: "1bcc048252e13edb35021084dd24ad1d7f7adf9eb9cd9ee5fbc291a0ef7df189"},
	{from: 41, release: "schema 41", digest: "1bcc048252e13edb35021084dd24ad1d7f7adf9eb9cd9ee5fbc291a0ef7df189", statements: []string{
		`ALTER TABLE invitation_email_log ADD COLUMN inviter TEXT NOT NULL DEFAULT ''`,
		`CREATE INDEX idx_invitation_email_log_inviter ON invitation_email_log(inviter, sent_at)`,
	}},
	{from: 42, release: "schema 42", digest: "0674849f24548cae23bd6c39f3634113014b66559f193af9522ed30a3dcb523d", statements: schema43CreditIndexStatements},
	{from: 43, release: "schema 43", digest: "7fe46a7554104b26ea25bac28ab7a719513991ad4f42af62a9cf7d9260bfc000", statements: []string{
		`CREATE TABLE limit_events (
    kind TEXT NOT NULL CHECK (kind <> ''),
    digest TEXT NOT NULL CHECK (length(digest) = 64),
    at BIGINT NOT NULL
)`,
		`CREATE INDEX idx_limit_events_key ON limit_events(kind, digest, at)`,
		`INSERT INTO limit_events (kind, digest, at) SELECT 'invitation_email_recipient', address, sent_at FROM invitation_email_log`,
		`INSERT INTO limit_events (kind, digest, at) SELECT 'invitation_email_account', inviter, sent_at FROM invitation_email_log WHERE inviter <> ''`,
		`DROP TABLE invitation_email_log`,
	}, backfill: backfillTeamInvitationEventsTx},
	{from: 44, release: "schema 44", digest: "50a203c84b6ea92553a672d9978970d4513360d914bc5e42459f531559c52d5e", statements: []string{
		`CREATE INDEX IF NOT EXISTS idx_capabilities_recent_claim_observation ON capabilities(last_used_at) WHERE claim_observation_json IS NOT NULL`,
	}},
	{from: 45, release: "schema 45", digest: "025d47af18db1982cc04438f2da81cfcf08d1c1a63f4e6aeb78de11f352a485e", statements: schema46RunIndexStatements},
	// safety: SQLite holds its startup writer transaction. PostgreSQL holds an exclusive lock on runs
	// from ALTER TABLE through commit. On a shared machine, a 2.27 GB SQLite store with 1,000 live seals
	// and one million jobs took about 50 s to back up and 32 s to backfill.
	{from: 46, release: "schema 46", digest: schema46Digest, statements: []string{
		`ALTER TABLE runs ADD COLUMN claim_spec_json BLOB`,
	}, backfill: func(ctx context.Context, tx *storeTx) error { return tx.operator.backfillClaimSpecTx(ctx, tx) }},
	{from: 47, release: "schema 47", digest: schema47Digest, statements: schema48IndexStatements},
	{
		from: 48, release: "schema 48", digest: schema48Digest,
		statements: schema49ReaperIndexes, backfill: installSQLiteQueue,
	},
	{
		from: 49, release: "schema 49", digest: schema49Digest,
		statements: schema50OwnerSnapshotStatements, postgresStatements: []string{},
		backfill: func(ctx context.Context, tx *storeTx) error { return tx.operator.upgradeOwnerSnapshotTriggers(ctx, tx) },
	},
	{from: 50, release: "schema 50", digest: schema50Digest, statements: []string{
		strings.Replace(runEventCountersTable, "CREATE TABLE", "CREATE TABLE IF NOT EXISTS", 1),
		`INSERT INTO run_event_counters(team,run_id,event_count,event_bytes)
 SELECT team,id,event_count,event_bytes FROM runs WHERE event_count<>0 OR event_bytes<>0
 ON CONFLICT(team,run_id) DO NOTHING`,
	}},
	{from: 51, release: "schema 51", digest: schema51Digest, statements: retirementSchemaStatements},
	{from: 52, release: "schema 52", digest: schema52Digest, statements: schema53CapabilitySubjectStatements},
	// safety: PostgreSQL uses ACCESS EXCLUSIVE for additive column changes and SHARE for index creation before serving.
	{from: 53, release: "schema 53", digest: schema53Digest, statements: []string{
		`CREATE INDEX IF NOT EXISTS idx_nodes_award_schedule_pending ON nodes(team,run_id) WHERE (status='pending' AND (claimed_by IS NULL OR claimed_by='') AND ready_at IS NULL) OR (status<>'done' AND cancel_requested_at IS NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_nodes_run_unfinished ON nodes(team,run_id) WHERE status<>'done'`,
		`ALTER TABLE runs ADD COLUMN compact_exchange_json BLOB`,
		`ALTER TABLE runs ADD COLUMN compact_exchange_root TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE nodes ADD COLUMN compact_exchange_seal BLOB`,
	}},
	{from: 54, release: "schema 54", digest: schema54Digest, statements: []string{
		`ALTER TABLE runs ADD COLUMN list_inputs_json BLOB`,
	}, backfill: backfillRunListInputs},
	{from: 55, release: "schema 55", digest: schema55Digest, statements: runnerInventoryIndexes},
	{from: 56, release: "schema 56", digest: schema56Digest, statements: []string{
		capabilityRetentionIndex, capabilityRetentionPrefixIndex,
		`DROP INDEX idx_blob_records_digest`, blobDigestRepoIndex,
		`DROP INDEX idx_blob_records_manifest`, blobManifestRepoIndex,
	}},
	{from: 57, release: "schema 57", digest: schema57Digest, statements: []string{machineRunArrivalsDDL, machineRunArrivalsIndex}},
	{from: 58, release: "schema 58", digest: schema58Digest, statements: []string{
		`ALTER TABLE runs ADD COLUMN concurrency_repository TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN concurrency_ref TEXT NOT NULL DEFAULT ''`,
		activeConcurrencyIndex,
	}},
	{from: 59, release: "schema 59", digest: schema59Digest, statements: []string{
		`ALTER TABLE runs ADD COLUMN code_name TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN code_name_unknown TEXT NOT NULL DEFAULT ''`,
		codeNameIndex,
		`UPDATE runs SET code_name_unknown='the run''s plan was sealed before code was named' WHERE sealed_at IS NOT NULL`,
		`UPDATE runs SET code_name_unknown='the run ended before its code was named' WHERE sealed_at IS NULL AND finished_at IS NOT NULL`,
	}, postgresStatements: []string{
		`ALTER TABLE runs ADD COLUMN code_name TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN code_name_unknown TEXT NOT NULL DEFAULT ''`,
		`UPDATE runs SET code_name_unknown='the run''s plan was sealed before code was named' WHERE sealed_at IS NOT NULL`,
		`UPDATE runs SET code_name_unknown='the run ended before its code was named' WHERE sealed_at IS NULL AND finished_at IS NOT NULL`,
	}},
}

// perf: local peer authentication reads roots in creation order. The partial index excludes per-job awards.
// safety: on PostgreSQL index creation blocks capability writes until the upgrade commits.
var schema53CapabilitySubjectStatements = []string{
	`CREATE INDEX idx_capabilities_subject_root ON capabilities(team,subject_kind,subject_id,created_at,prefix) WHERE parent_id IS NULL`,
}

// safety: PostgreSQL index builds take SHARE locks on runs, nodes, triggers and eval_units
// until the upgrade transaction commits. The controller upgrades before serving.
var schema49ReaperIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_nodes_due_lease ON nodes(lease_expires_at) WHERE claimed_by IS NOT NULL AND status<>'done'`,
	`CREATE INDEX IF NOT EXISTS idx_nodes_claim_attention ON nodes(ready_at,run_id,node_id) WHERE status='pending' AND ready_at IS NOT NULL AND claimed_by IS NULL AND cancel_requested_at IS NULL`,
	`CREATE INDEX IF NOT EXISTS idx_runs_reap_children ON runs(team,id) WHERE parent_run_id<>'' AND status IN ('pending','running') AND retry_of='' AND cancel_requested_at IS NULL`,
	`CREATE INDEX IF NOT EXISTS idx_triggers_due_lease ON triggers(lease_expires_at) WHERE status='claimed'`,
	`CREATE INDEX IF NOT EXISTS idx_triggers_due_expiry ON triggers(expires_at) WHERE status IN ('pending','claimed')`,
	`CREATE INDEX IF NOT EXISTS idx_runs_reap_cancel ON runs(team,id) WHERE status IN ('pending','running') AND cancel_requested_at IS NOT NULL`,
	`CREATE INDEX IF NOT EXISTS idx_eval_units_due_lease ON eval_units(lease_expires_at) WHERE status IN ('pending','claimed','running') AND claimed_by IS NOT NULL`,
	`CREATE INDEX IF NOT EXISTS idx_eval_units_due_expiry ON eval_units(expires_at) WHERE status IN ('pending','claimed','running') AND expires_at IS NOT NULL`,
	`CREATE INDEX IF NOT EXISTS idx_eval_units_reap_active ON eval_units(team,run_id) WHERE status IN ('pending','claimed','running')`,
}

// safety: on PostgreSQL each build holds a write-blocking lock on its table until the upgrade commits, and each
// reads its whole table once: runs, nodes, triggers, source_uploads, blob_records, blob_receipts and cron_fires.
// That is safe only because the controller opens the store before it serves. The new tables start empty.
var retirementSchemaStatements = []string{
	`CREATE TABLE run_retirements (
    team TEXT NOT NULL REFERENCES teams(name),
    run_id TEXT NOT NULL,
    reason TEXT NOT NULL CHECK(reason <> ''),
    marked_at BIGINT NOT NULL,
    attempts BIGINT NOT NULL DEFAULT 0 CHECK(attempts >= 0),
    next_at BIGINT NOT NULL,
    PRIMARY KEY(team,run_id)
)`,
	`CREATE INDEX idx_run_retirements_due ON run_retirements(next_at,team,run_id)`,
	`CREATE INDEX idx_runs_team_finished ON runs(team,finished_at,id) WHERE finished_at IS NOT NULL`,
	`CREATE INDEX idx_source_uploads_bound_run ON source_uploads(team,bound_run_id) WHERE bound_run_id IS NOT NULL`,
	`CREATE INDEX idx_blob_records_run ON blob_records(team,run_id) WHERE run_id IS NOT NULL`,
	`CREATE INDEX idx_blob_receipts_run ON blob_receipts(team,run_id)`,
	`CREATE INDEX idx_cron_fires_run ON cron_fires(team,run_id) WHERE run_id IS NOT NULL`,
	`CREATE INDEX idx_nodes_requirements_ref ON nodes(team,claim_requirements_ref) WHERE claim_requirements_ref IS NOT NULL`,
	`CREATE INDEX idx_triggers_requirements_ref ON triggers(team,claim_requirements_ref) WHERE claim_requirements_ref IS NOT NULL`,
	`CREATE TABLE run_pins (
    team TEXT NOT NULL REFERENCES teams(name),
    run_id TEXT NOT NULL,
    pinned_by TEXT NOT NULL,
    pinned_at BIGINT NOT NULL,
    PRIMARY KEY(team,run_id),
    FOREIGN KEY(team,run_id) REFERENCES runs(team,id) ON DELETE CASCADE
)`,
	`CREATE INDEX idx_runs_branch_finished ON runs(team,git_branch,finished_at,id) WHERE finished_at IS NOT NULL`,
	`CREATE INDEX idx_runs_parent ON runs(team,parent_run_id) WHERE parent_run_id IS NOT NULL AND parent_run_id <> ''`,
	`CREATE INDEX idx_runs_replay_of ON runs(team,replay_of_run_id) WHERE replay_of_run_id <> ''`,
}

var schema48NewIndexes = []string{
	`CREATE INDEX idx_nodes_claim_context_fk ON nodes(team,claim_context_ref) WHERE claim_context_ref IS NOT NULL`,
	`CREATE INDEX idx_triggers_claim_context_fk ON triggers(team,claim_context_ref) WHERE claim_context_ref IS NOT NULL`,
	`CREATE INDEX idx_runs_list_started ON runs(team,(COALESCE(started_at,0)),id)`,
	`CREATE INDEX idx_nodes_run_attention ON nodes(team,run_id,node_id) WHERE ready_at IS NOT NULL AND claimed_by IS NULL AND ` + nodeNotDone + ` AND attention_reason != ''`,
	`CREATE INDEX idx_nodes_accepted_expansions ON nodes(team,run_id,seq,node_id) WHERE expansion_body IS NOT NULL`,
}

// safety: PostgreSQL holds each build's write lock until the upgrade commits. Three builds scan nodes.
// Dropping the old list indexes blocks reads of runs until commit. Schedule an in-place upgrade accordingly.
var schema48IndexStatements = append(slices.Clone(schema48NewIndexes),
	`DROP INDEX idx_runs_pipeline`,
	`DROP INDEX idx_runs_branch_started`,
	`CREATE INDEX idx_runs_pipeline ON runs(team,pipeline,(COALESCE(started_at,0)),id)`,
	`CREATE INDEX idx_runs_branch_started ON runs(team,git_branch,(COALESCE(started_at,0)),id)`,
)

const runEventCountersTable = `CREATE TABLE run_event_counters (
    team TEXT NOT NULL REFERENCES teams(name),
    run_id TEXT NOT NULL,
    event_count BIGINT NOT NULL CHECK(event_count >= 0),
    event_bytes BIGINT NOT NULL CHECK(event_bytes >= 0),
    PRIMARY KEY (team, run_id),
    FOREIGN KEY(team,run_id) REFERENCES runs(team,id) ON DELETE CASCADE
)`

// safety: on PostgreSQL each build blocks writes to runs and the drop blocks all access to it until the upgrade
// commits, which is safe because the controller opens the store before it serves.
var schema46RunIndexStatements = []string{
	`CREATE INDEX idx_runs_live ON runs(team,id) WHERE status IN ('pending','running')`,
	`CREATE INDEX idx_runs_list_filter ON runs(team,number,status,git_sha,parent_run_id,started_at,finished_at)`,
	`DROP INDEX idx_runs_live_children`,
}

// safety: in the upgrade transaction PostgreSQL blocks ledger writes during each build (about 2 s per million
// credit_charges rows, extrapolated) and all credit_charges access from the drop until commit. That is safe only
// because the controller opens the store before it serves; past about a million rows, build CONCURRENTLY outside it.
var schema43CreditIndexStatements = []string{
	`CREATE INDEX idx_credit_charges_team_mode_amount ON credit_charges(team, payment_mode, amount_micro)`,
	`DROP INDEX idx_credit_charges_team_amount`,
	`CREATE INDEX idx_billing_awards_unsettled ON billing_awards(team) WHERE settled_at IS NULL`,
}

var schema39RunEventStatements = []string{`CREATE TABLE run_event_subscriptions (
    team TEXT NOT NULL REFERENCES teams(name),
    id TEXT NOT NULL CHECK(id <> ''),
    url TEXT NOT NULL CHECK(url <> ''),
    event_types TEXT NOT NULL,
    statuses TEXT NOT NULL DEFAULT '[]',
    pipelines TEXT NOT NULL DEFAULT '[]',
    repositories TEXT NOT NULL DEFAULT '[]',
    secret TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_principal TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY(team,id)
)`, `CREATE TABLE run_event_deliveries (
    team TEXT NOT NULL REFERENCES teams(name),
    subscription_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    body BLOB NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('pending','sending','succeeded','failed')),
    attempts BIGINT NOT NULL DEFAULT 0 CHECK(attempts >= 0),
    next_at BIGINT NOT NULL,
    send_until BIGINT,
    deadline_at BIGINT NOT NULL,
    last_status BIGINT,
    last_error TEXT NOT NULL DEFAULT '',
    created_at BIGINT NOT NULL,
    finished_at BIGINT,
    PRIMARY KEY(team,subscription_id,event_id),
    FOREIGN KEY(team,subscription_id) REFERENCES run_event_subscriptions(team,id) ON DELETE CASCADE,
    FOREIGN KEY(team,run_id) REFERENCES runs(team,id) ON DELETE CASCADE
)`, `CREATE INDEX idx_run_event_deliveries_due ON run_event_deliveries(next_at) WHERE state IN ('pending','sending')`, `CREATE INDEX idx_run_event_deliveries_run ON run_event_deliveries(team,run_id)`}

var schema35ActionsStatements = []string{`CREATE TABLE github_actions_approvals (
    team TEXT NOT NULL,
    repository_id BIGINT NOT NULL,
    workflow TEXT NOT NULL,
    runner TEXT NOT NULL,
    workflow_ref TEXT NOT NULL,
    approval_id TEXT NOT NULL UNIQUE,
    PRIMARY KEY(team,repository_id,workflow,runner),
    FOREIGN KEY(team,repository_id) REFERENCES github_runner_bindings(team,repository_id) ON DELETE CASCADE
)`, `CREATE TABLE github_actions_dispatches (
    receipt TEXT NOT NULL PRIMARY KEY,
    team TEXT NOT NULL,
    run_id TEXT NOT NULL,
    node_id TEXT NOT NULL,
    queue_started_at BIGINT NOT NULL,
    generation BIGINT NOT NULL,
    approval_id TEXT NOT NULL,
    installation_id BIGINT NOT NULL,
    repository_id BIGINT NOT NULL,
    repository_owner_id BIGINT NOT NULL,
    repository TEXT NOT NULL,
    workflow TEXT NOT NULL,
    workflow_ref TEXT NOT NULL,
    workflow_sha TEXT NOT NULL DEFAULT '',
    runner TEXT NOT NULL,
    policy_revision TEXT NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('requested','sending','accepted','refused','uncertain','cancelled')),
    reason TEXT NOT NULL DEFAULT '',
    send_until BIGINT NOT NULL DEFAULT 0,
    provider_run_id TEXT NOT NULL DEFAULT '',
    provider_attempt TEXT NOT NULL DEFAULT '',
    cancel_sent BIGINT NOT NULL DEFAULT 0,
    UNIQUE(team,run_id,node_id,queue_started_at,generation),
    FOREIGN KEY(team,run_id,node_id) REFERENCES nodes(team,run_id,node_id) ON DELETE CASCADE
)`, `CREATE INDEX idx_actions_dispatch_sender ON github_actions_dispatches(state,send_until) WHERE state IN ('requested','sending')`, `CREATE INDEX idx_actions_dispatch_live ON github_actions_dispatches(state) WHERE state<>'cancelled'`, `CREATE INDEX idx_actions_dispatch_cancellation ON github_actions_dispatches(state,cancel_sent) WHERE provider_run_id<>''`}

// safety: SQLite cannot add a foreign key, and these schema 35 tables have no inbound references.
func actionsTeamForeignKeyUpgrade() []string {
	return []string{
		`ALTER TABLE github_actions_approvals RENAME TO github_actions_approvals_schema35`,
		strings.Replace(schema35ActionsStatements[0], "team TEXT NOT NULL,", "team TEXT NOT NULL REFERENCES teams(name),", 1),
		`INSERT INTO github_actions_approvals(team,repository_id,workflow,runner,workflow_ref,approval_id) SELECT team,repository_id,workflow,runner,workflow_ref,approval_id FROM github_actions_approvals_schema35`,
		`DROP TABLE github_actions_approvals_schema35`,
		`ALTER TABLE github_actions_dispatches RENAME TO github_actions_dispatches_schema35`,
		strings.Replace(schema35ActionsStatements[1], "team TEXT NOT NULL,", "team TEXT NOT NULL REFERENCES teams(name),", 1),
		`INSERT INTO github_actions_dispatches(receipt,team,run_id,node_id,queue_started_at,generation,approval_id,installation_id,repository_id,repository_owner_id,repository,workflow,workflow_ref,workflow_sha,runner,policy_revision,state,reason,send_until,provider_run_id,provider_attempt,cancel_sent) SELECT receipt,team,run_id,node_id,queue_started_at,generation,approval_id,installation_id,repository_id,repository_owner_id,repository,workflow,workflow_ref,workflow_sha,runner,policy_revision,state,reason,send_until,provider_run_id,provider_attempt,cancel_sent FROM github_actions_dispatches_schema35`,
		`DROP TABLE github_actions_dispatches_schema35`,
		schema35ActionsStatements[2], schema35ActionsStatements[3], schema35ActionsStatements[4],
	}
}

// safety: before schema 44 the daily invitation count per team read the invitations themselves, so the upgrade
// records the last day of them in limit_events; SQLite has no SHA-256 in SQL, so the digests are computed here.
func backfillTeamInvitationEventsTx(ctx context.Context, tx *storeTx) error {
	now := tx.now(ctx)
	if tx.err != nil {
		return tx.err
	}
	rows, err := tx.queryContext(ctx, `SELECT team, created_at FROM invitations WHERE created_at > ?`,
		now.Add(-teamInvitationsPerDay.window).UnixNano())
	if err != nil {
		return err
	}
	type event struct {
		team string
		at   int64
	}
	var events []event
	for rows.Next() {
		var e event
		if err := rows.Scan(&e.team, &e.at); err != nil {
			return errors.Join(err, rows.Close())
		}
		events = append(events, e)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, e := range events {
		if _, err := tx.execContext(ctx, `INSERT INTO limit_events (kind, digest, at) VALUES (?, ?, ?)`,
			teamInvitationsPerDay.kind, limitKeyDigest(e.team), e.at); err != nil {
			return err
		}
	}
	return nil
}

func schemaUpgradeFrom(version int) (schemaUpgrade, bool) {
	i := slices.IndexFunc(schemaUpgrades, func(u schemaUpgrade) bool { return u.from == version })
	if i < 0 {
		return schemaUpgrade{}, false
	}
	return schemaUpgrades[i], true
}

func upgradeSchemaTx(ctx context.Context, tx *storeTx, version int, path string) error {
	start := version
	for version < expectedSchemaVersion {
		step, ok := schemaUpgradeFrom(version)
		if !ok {
			return schemaMismatchError(version, path)
		}
		recorded, err := recordedBaselineDigestTx(ctx, tx, version)
		if err != nil {
			return err
		}
		if recorded != step.digest {
			return schemaUpgradeDigestError(step, recorded, path)
		}
		if version == start && tx.dialect == DialectSQLite && path != "" {
			if err := backupSQLiteBeforeUpgrade(ctx, path, version); err != nil {
				return err
			}
		}
		statements := step.statements
		if tx.dialect == DialectPostgres && step.postgresStatements != nil {
			statements = step.postgresStatements
		}
		for _, statement := range statements {
			translated, err := translateSchema(statement, tx.dialect)
			if err == nil {
				_, err = tx.execContext(ctx, translated)
			}
			if err != nil {
				return fmt.Errorf("upgrade store schema %d to %d: %w; the store is unchanged", version, version+1, err)
			}
		}
		if step.backfill != nil {
			if err := step.backfill(ctx, tx); err != nil {
				return fmt.Errorf("upgrade store schema %d to %d: %w; the store is unchanged", version, version+1, err)
			}
		}
		next := schemaBaselineDigest()
		if version+1 < expectedSchemaVersion {
			following, ok := schemaUpgradeFrom(version + 1)
			if !ok {
				return schemaMismatchError(version+1, path)
			}
			next = following.digest
		}
		if _, err := tx.execContext(ctx, `UPDATE sparkwing_schema_version SET version = ?, applied_at = ?, baseline_digest = ? WHERE version = ?`,
			version+1, time.Now().UnixNano(), next, version); err != nil {
			return fmt.Errorf("record store schema %d: %w", version+1, err)
		}
		version++
	}
	return nil
}

// safety: a store without the digest column predates every release this binary upgrades, so it reads as missing.
func recordedBaselineDigestTx(ctx context.Context, tx *storeTx, version int) (string, error) {
	hasDigest, err := hasBaselineDigestColumnTx(ctx, tx)
	if err != nil || !hasDigest {
		return "", err
	}
	var recorded string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(baseline_digest, '') FROM sparkwing_schema_version WHERE version = ?`, version).Scan(&recorded); err != nil {
		return "", fmt.Errorf("read schema baseline digest: %w", err)
	}
	return recorded, nil
}

// safety: SQLite upgrades under BEGIN IMMEDIATE, so the backup and index builds hold concurrent writers.
var schema50OwnerSnapshotStatements = []string{
	`CREATE TABLE run_revisions (
    team TEXT NOT NULL REFERENCES teams(name),
    run_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    revision BIGINT NOT NULL,
    topology BIGINT NOT NULL,
    PRIMARY KEY(team,run_id),
    FOREIGN KEY(team,run_id) REFERENCES runs(team,id) ON DELETE CASCADE
)`,
	`CREATE TABLE node_revisions (
    team TEXT NOT NULL REFERENCES teams(name),
    run_id TEXT NOT NULL,
    node_id TEXT NOT NULL,
    revision BIGINT NOT NULL,
    PRIMARY KEY(team,run_id,node_id),
    FOREIGN KEY(team,run_id) REFERENCES runs(team,id) ON DELETE CASCADE
)`,
	`CREATE INDEX idx_node_revisions_revision ON node_revisions(team,run_id,revision)`,
}
