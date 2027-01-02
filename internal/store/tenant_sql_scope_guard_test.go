package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

// safety: every entry carries its reason and the guard refuses an empty
// one, because an exemption without a reason is a silenced failure.
var reviewedUnscopedSQL = map[string]string{
	"(*Operator).backfillClaimSpecTx":            "the schema upgrade projects each stored seal into the same row inside the exclusive migration transaction",
	"(*Operator).upgradeOwnerSnapshotTriggers":   "Schema migration initializes revisions for every existing run.",
	"(*Operator).restoreBillingClock":            "startup recovers the transaction clock floor from every team's unsettled billing facts without returning tenant data",
	"(*Operator).checkOIDCAuditPrivacy":          "configured startup checks completed privacy reconciliation across every team and refuses late raw OIDC identities without disclosing their values",
	"(*Operator).reconcileOIDCAudit":             "the pending schema 40 privacy migration scrubs every team's retained OIDC history through exact payload mappings and commits its own audit receipt",
	"(*Operator).prepareOIDCScrub":               "the pending schema 40 privacy migration reads raw OIDC payloads across teams to compute exact replacements before opening its update guard",
	"(*Operator).migrateRunnerLabelsTx":          "startup freezes pre-upgrade labels for all enrolled roots in the migration transaction; each read and update binds a globally unique capability prefix",
	"(*Operator).NextActionsDispatch":            "the deployment sender expires leases and discovers work across teams; every approval, binding, installation, node and receipt joins on that work row team",
	"(*Operator).PendingActionsCancellations":    "the deployment sender invalidates and enumerates receipts across teams; consent, runs and attempts correlate with each receipt team and exact job",
	"(*Operator).FinishActionsDispatch":          "the deployment sender records one outcome by the globally unique receipt it took from the cross-team queue",
	"(*Operator).FinishActionsCancellation":      "the deployment sender acknowledges one provider cancellation by its globally unique receipt",
	"(*Operator).FinishSkippedActionsDispatch":   "the deployment sender cancels its own unsent receipt by the globally unique queue identity",
	"(*Operator).ClaimRunEventDeliveries":        "the delivery sender fails expired rows and leases due deliveries across teams; each subscription joins on its delivery's team and each lease update binds that team",
	"(*Operator).unawaitedChildrenQuery":         "the maintenance sweep finds abandoned children across all teams; parent and node joins equate their teams to the child team",
	"(*Operator).DeleteExpiredLogObjects":        "maintenance deletes every team's log objects past their retention class, matching each slot to its own stream and retiring it by its own team key",
	"(*Operator).ClaimFailedRefundNotices":       "the billing pass finds every team's failed queued refunds once and marks each announced by its own team key",
	"(*Operator).setPaymentModeTx":               "startup cutover checks all teams for open test work and restarts every storage watermark before serving",
	"(*Operator).claimObserverLookup":            "claim placement discovers live claimant observations across teams, then checks every pair against authenticated scope",
	"(*Operator).claimOverflowAccountsTx":        "deployment claims gather each live team's overflow policy before the shared eligibility predicate filters pairs",
	"(*Operator).claimTargetTeamTx":              "only the Cloud launcher resolves a globally named run; other claimants query their authenticated team before kind or trust diagnostics",
	"(*Operator).cancelRestoredSchedulesTx":      "offline restore cancels every tenant scheduled run through its scoped lifecycle owner before preparation is recorded",
	"(*Operator).AcknowledgeRestore":             "offline restore acknowledgement advances every tenant schedule past the recovery window before schedules resume",
	"(*Operator).installAuditProtection":         "baseline audit collision protection checks globally unique event IDs across teams",
	"(*Operator).installRunTombstones":           "baseline tombstone trigger writes OLD.team for each deleted run, including bulk retention and purge",
	"(*Operator).readAuthorityNodeAtTx":          "a global capability prefix or session hash identifies authority before its authenticated team and immutable membership epoch can be resolved",
	"(*Operator).recordSessionMembershipsTx":     "sign-in discovers all current memberships of its authenticated session before recording each through a tenant handle",
	"(*Operator).lookupSessionTx":                "a global session digest identifies the one session being validated and renewed before its team is known",
	"(*Operator).setupAuthorityRefsTx":           "bootstrap completion discovers the deployment seed and its complete descendant graph across teams before locking them",
	"(*Operator).authorityLineageTx":             "seed completion and operator team-admin reissue follow globally unique parent prefixes and session hashes to every descendant before locking them",
	"(*Operator).liveAuthorityTx":                "operator team-admin reissue rechecks one globally unique capability prefix or session hash from a locked lineage before revoking it",
	"(*Operator).acquireRowLock":                 "the complete ordered lock set contains verified global authority hashes and installation IDs whose tenant is discovered by the mutation",
	"(*Operator).discoverAccountTeams":           "account session creation discovers every current membership before acquiring the complete ordered team and account lock set",
	"(*Operator).discoverAccountSessionLocks":    "account mutations discover every session and its selected team before locking account ancestry",
	"(*Operator).discoverDeletionAuthorityLocks": "account and team deletion discover globally selected credentials and their teams before revoking exact rows",
	"(*Operator).discoverDeletionAccountLocks":   "account deletion discovers all memberships that account mutations can update before locking them",
	"(*Operator).discoverAccountDeletionLocks":   "deleting one deployment account discovers all affected memberships and ledger teams before taking the complete lock set",

	"(*Operator).ComputeUsage":              "deployment capacity sums metered awards from every tenant",
	"(*Operator).WarmCapacity":              "deployment warm capacity reports start distributions, cold waits, upsizes and active teams across all tenants",
	"(*Operator).ListWaitingNodes":          "deployment attention samples every tenant queue before updating individual tenant nodes",
	"(*Operator).setNodeAttentionBatch":     "the deployment attention sweep joins every bound batch tuple by team, run and node, and joins its eligibility check by the same team and run",
	"(*Operator).MarkBlobTombstones":        "garbage collection compares every tenant blob with the complete live reference graph",
	"(*Operator).markSQLiteBlobTombstones":  "each tombstone copies its team and digest from the corresponding blob, checked against reachability for that same team",
	"(*Operator).SealAbandonedLogStreams":   "log maintenance discovers abandoned streams across every tenant",
	"(*Operator).dueRunEffects":             "the completion worker discovers due effects across tenants before dispatching each tenant run",
	"(*Operator).cancelUnawaitedChildren":   "the reaper discovers live child runs across tenants whose parent no longer awaits them, then cancels each by its own team key",
	"(*Operator).expiredUnits":              "the reaper discovers expired execution units across tenants before expiring each exact unit",
	"(*Operator).launcherKeysTx":            "launcher observations name global unit identities whose stored fence and capability ancestry prove ownership before any award is returned",
	"(*Operator).launcherPrefixesTx":        "launcher reconciliation discovers every tenant award before validating each exact award",
	"(*Operator).lockMaintenanceCapacityTx": "the concurrency pass locks capacity entries across tenants before maintaining each tenant key",
	"(*Operator).retainedStorageTeams":      "storage billing discovers every live tenant holding retained records or blobs",
	"(*Operator).PendingRetirements":        "the retirement worker resumes every team's marked runs; the run join equates its team to the mark's",
	"(*Operator).MarkExpiredRuns":           "the cap on marked runs counts every team's marks, because one deployment's deletes are what stall",
	"(*Operator).deleteRetentionEffectsTx":  "retention discovers settled effects across tenants before deleting exact tenant effect keys",
	"(*Operator).SearchTeams":               "the operator console searches every tenant and its owners by deployment search text",
	"(*Operator).postgresQueueCounts":       "reads the deployment-wide queue metric from the active job snapshot",
	"(*Operator).queueRecountQuery":         "reconstructs the deployment's aggregate queue gauge across every team",
	"(*Operator).queueRunDelta":             "the trigger's OLD.team and OLD.id bind its count to the one run being updated or deleted",
	"(*Operator).nodeRunActiveSQL":          "the shared predicate correlates a node with its own run; its enclosing statement supplies the tenant scope",
	"(*Operator).paidGrantForPaymentTx":     "a verified provider payment identity resolves its paid grant before its tenant is known",
	"(*Operator).accountHasOtherTeamTx":     "an account must retain another membership when deleting its current tenant; account identity spans tenants",

	"(*Operator).abandonExpiredBlobUploads": "maintenance selects expired uploads across teams, then abandons each through its scoped transaction owner",
	"(*Operator).ExpireSourceUploads":       "maintenance selects expired source tickets across teams, then expires each exact tenant ticket in its own transaction",
	"(*Operator).DeleteExpiredBlobStaging":  "maintenance selects settled blob tickets across teams, then marks each exact tenant ticket after its staging delete",
	"(*Operator).EnsureBootstrapCapability": "the deployment bootstrap seed is a teamless capability, and startup compares a mounted seed with it by prefix",
	"(*Operator).launcherAwardPrefixTx":     "launcher reconciliation resolves the exact public unit fence across tenants before rechecking the launcher ancestry and reservation",

	"(*Operator).recordAudit":                    "the shared event writer accepts an explicit nullable team because deployment account events have no tenant",
	"(*Operator).githubInstallationConnectionTx": "a global installation ID resolves its tenant before tenant-scoped mutation or delivery scheduling",
	"(*Operator).revokeSelectedCapabilitiesTx":   "account and team deletion supply a checked selector, then revoke each selected credential through its full authority ancestry",

	"(*Operator).hasDeploymentAdministratorTx":  "deployment readiness and the bootstrap gate select only credentials whose team is NULL, then validate their complete live ancestry",
	"(*Operator).LookupCapability":              "a presentation digest identifies the credential before its tenant is known",
	"(*Operator).bindCompletedPageTx":           "a verified page completion resolves its team from the session correlation committed before payment",
	"(*Operator).RecordsPaymentParent":          "a verified provider event names provider identities before its tenant is known",
	"(*Operator).OpenStandingRequests":          "the operator console queue lists every team's open standing requests",
	"(*Operator).loadCapabilityRecordAtTx":      "globally unique prefixes resolve the complete authority envelope before its tenant and ancestry are checked",
	"(*Operator).persistCapabilityTx":           "indexed columns, including nullable team, are serialized from the complete authority envelope in one INSERT",
	"(*Operator).deleteRetentionCapabilitiesTx": "the elected deployment pass removes ended credentials across teams while preserving cross-team ancestry",

	"(*Operator).refundableBillingSecondsTx": "the deployment credit sampler totals unsettled awards across teams from their immutable billing records",
	"(*Operator).CollectBlobTombstones":      "the elected blob collector visits expired tombstones across teams and deletes each exact tenant digest",
	"(*Operator).maintainRetentionTx":        "the elected maintenance pass counts retained pins and records across all teams",
	"(*Operator).deleteRetentionRecordsTx":   "the elected maintenance pass selects expired records across teams and deletes exact tenant record keys",

	"(*Operator).controllerRunsPage":        "the elected controller enumerates active controller-owned runs across teams, then settles each exact tenant/run under the same lease fence",
	"(*Operator).authenticationAuthorityTx": "a globally unique presentation digest identifies the credential before its tenant and current membership are known",
	"(*Operator).revokeAuthorityTx":         "the authorized revocation path names its exact capability or session by global identity",
	"(*Operator).lockUnitsTx":               "a unit's globally unique run id yields the team its owner, run and job locks are scoped by",
	"(*Operator).loadMatchingRunTx":         "reads the run's team by global id, then refuses a foreign claimant unless it holds deployment launcher authority",
	"(*Operator).loadAwardRowAtTx":          "awards derive team from the globally identified unit and check it against the authenticated claimant before issuing authority",
	"(*Operator).deleteRetentionMetricsTx":  "the elected deployment maintenance pass selects expired metrics across teams and deletes each exact team/run/job/time identity",
	"(*Operator).deleteRetentionIdentityTx": "the elected deployment maintenance pass expires every team's spent identity rows while preserving session ancestry",
	"(*Operator).closeRefundedQueueTx":      "a provider refund names a payment identity, and a queued refund it covers is settled for whichever team queued it",
	"(*Operator).reconcileSetupStateTx":     "a verified setup event resolves its payer from the setup correlation committed before payment",
	"(*Operator).discoverPaymentTeamsTx":    "payment identity discovers the affected team set before taking team and ledger locks",
	"(*Operator).reducePaymentStateTx":      "a verified refill payment names its provider payment, which resolves the one refill that recorded it",
	"(*Operator).reconcilePaymentStateTx":   "the payment owner resolves the payer by mode and provider payment identity before settling its normalized state",
	"(*Operator).paymentTeamTx":             "a provider payment identity is resolved to the checkout or refill that took it before its team is known",
	"(*Operator).CreditLedgerTotals":        "the deployment credit sampler totals every team's ledger in one snapshot",
	"(*Operator).EachDueRefill":             "the elected refill worker lists teams with refill on and open refills, then authorizes each under that team's lock immediately before its call",
	"(*Operator).applyCheckoutPaymentTx":    "a verified event resolves its committed checkout by configured mode and provider session, then rejects payment identities already used by any other checkout",

	"(*Operator).DueCardRefunds":            "the payment worker lists every team's queued refunds in one pass",
	"(*Operator).runOwnerTx":                "asks which team owns an id, so an answer scoped to the asker is no answer",
	"(*Operator).SampleSealedSecrets":       "samples envelopes from any team to prove the configured key opens them before the startup reseal writes anything",
	"(*Operator).unlinkAccountIdentityTx":   "ends one account's sessions in every team, because the sign-in it removed could have opened any of them",
	"(*Operator).DeleteSession":             "ends the one session whose globally unique digest the caller presented, before its team is known",
	"(*Operator).mintCSRFKey":               "a new signing key cannot sign any team's live sessions, so key and sessions rotate together",
	"(*Operator).resolveSignInTx":           "counts one account's memberships in every team, because a sign-in decides whether that human has any team at all",
	"(*Operator).approveOneTx":              "counts one account's memberships in every team, because an admission decides whether that human needs a personal space",
	"(*Operator).settleActiveTeamTx":        "picks the account's first team from all of its memberships when its sticky team is gone",
	"(*Operator).AccountMemberships":        "lists the teams one account belongs to, which is a question across teams by definition",
	"(*Operator).OpenInvitationsForAccount": "lists the invitations addressed to the account's verified emails from every team that sent one",
	"(*Operator).AcceptAccountInvitation":   "finds the invitation by its global id to lock its team before rechecking the account and committing the scoped acceptance",
	"(*Operator).acceptAccountInvitationTx": "finds an invitation by its id before the team is known; the accepting write then names that team",
	"(*Operator).deleteAccountTx": "removes one account from every team it belongs to and relabels the rows it " +
		"left in each, because an account is the deployment's and reaches teams only through memberships",

	"(*Operator).relabelPrincipalTx": "replaces a deleted account's name in every team's rows, because the account " +
		"belonged to the deployment and acted in each of its teams",
	"(*Operator).grantCreatorTeamsTx": "lists every team holding grants a deleted account created, to lock each team's ledger " +
		"before relabelling them",
	"(*Operator).ClaimInvitationEmail": "reads and marks one invitation by its globally unique ID for the deployment's sender, " +
		"whose daily caps count the inbox and the inviting account across every team",
	"(*Operator).GitHubAppInstallationTeam": "a webhook delivery and a repository's installation name no team, " +
		"so the installation's binding is how either finds the team it belongs to",
	"(*Operator).disputeHoldTx": "asks which payment and team a dispute's hold names, so a hold or reversal naming it for " +
		"another team is refused; a dispute id is unique across teams",

	"(*Operator).PruneEgressUsage": "expires every team's egress reports under the maintenance lease",
	"(*Operator).checkUnpaidTeamLimitTx": "counts the unpaid teams one account owns across every team, because the " +
		"unpaid team limit belongs to the account, not to any one team",
	"(*Operator).ownedTeamsTx": "lists the teams one account belongs to as owner, with each team's own owner and member counts, so the " +
		"account deletion can tell sole ownership from shared",

	"(*Operator).RunTeam": "asks which team owns a run id a sweep found across teams, so the sweep acts on it through that " +
		"team's handle; an answer scoped to the asker is no answer",
	"(*Operator).ListStorageQuotas": "the operator's storage report lists every team's quota, each keyed by its team " +
		"principal",
	"(*Operator).TopStorageTeams": "the operator's storage report ranks every team's monthly bytes, each keyed by its team " +
		"principal",
	"(*Operator).EgressUsageAcrossTeams": "reloads team egress totals into the controller alarm before serving",
}

// safety: operator-owned tables that carry a team column are judged like tenant tables; an entry
// names one statement's function and table with the reason it reads across teams.
var reviewedOperatorTableSQL = map[string]string{
	"(*Store).settlePaymentFacts|payment_events":   "a provider event replays by its own id before any team is known",
	"checkPaymentObjectTx|payment_events":          "a provider object's earlier events are found by the provider's id, whichever team they named",
	"paymentEventReplayTx|payment_events":          "a provider event replays by its own id before any team is known",
	"(*Operator).CreateDeviceLogin|device_logins":  "a device login has no team until a signed-in account approves it",
	"(*Operator).PendingDeviceLogin|device_logins": "a typed user code names the login before the approver's team is attached",
	"(*Operator).DecideDeviceLogin|device_logins":  "the approval writes the approver's team onto the login the typed user code names",
	"(*Operator).PollDeviceLogin|device_logins":    "the device proves the login by its device code digest; the redeemed credential is minted under the recorded team",
	"(*Operator).CancelDeviceLogin|device_logins":  "the device withdraws its own login by its device code digest",
}

// safety: each entry joins a tenant relation pinned by a key other than team, with the reason that key is safe.
var reviewedForeignKeyedJoins = map[string]string{
	"snapshotClearFinishedRun":            "SQLite trigger deletes only revisions for the terminal run at NEW.team and NEW.id.",
	"snapshotStampDelete":                 "SQLite trigger scopes the deletion to the team and run of OLD or NEW.",
	"snapshotStampWrite":                  "SQLite trigger scopes the stamp to the team and run of OLD or NEW.",
	"snapshotRunAdvance":                  "SQLite trigger scopes the revision to the team and run of OLD or NEW.",
	"(*Tenant).recordSessionMembershipTx": "a session is keyed by its hash across teams; m.team binds the tenant the row is written for",
}

// safety: a schema upgrade backfill reads one tenant table across every team once, inside the open transaction
// that migrates the store. Each entry is keyed function|table and covers only a plain read of that one table.
var reviewedUpgradeBackfillSQL = map[string]string{
	"backfillRunListInputs|runs": "the schema 55 upgrade projects each run under the team and id from the same row",
	"backfillTeamInvitationEventsTx|invitations": "the schema 44 upgrade reads every team's invitations of the last day " +
		"to record each in limit_events under its own team's digest",
}

// safety: claim search reads every claimable team; this statement binds each row's team from the
// proof heads the caller passed as one JSON parameter, so the guard cannot see the binding.
var reviewedClaimSearchSQL = map[string]string{
	"claimProofFactsTx": "joins requirement terms on each proof head's own team and requirements, both bound per head",
}

// safety: each entry names a function that splices a relation into its SQL at run time, which the guard
// cannot read, with the reason every relation it can splice is scoped.
var reviewedRuntimeRelations = map[string]string{
	"installQueueCounts":             "initializes deployment totals from the aggregate recount query",
	"installQueueCountTrigger":       "reads a derived set of deltas for the trigger's own row or run, and writes only deployment totals",
	"queueBucketSums":                "sums the queue recount and trigger sources without changing their scopes",
	"claimableUnitQueuedSQL":         "splices nodes, eval_units or triggers from queuedSources, each WHERE a.team = ?; TestEmptyPollExistenceCheckScopesEveryBranchToTheTeam renders every branch",
	"(*claimSQL).queuedTeamsSQL":     "the Cloud launcher lists which live teams hold queued units in nodes, eval_units or triggers, reading only team names; each team's units are then read by the search under that team's own facts",
	"(*Tenant).markForDeletionTx":    "deletes from a fixed list of tenant tables WHERE team = ?",
	"deleteTenantRowsTx":             "deletes each tenant-owned schema table WHERE team = ?",
	"(*Operator).relabelPrincipalTx": "relabels a deleted user's name in a fixed list of tables across every team",
	"usageStatement":                 "inserts into a fixed usage table keyed by (team, period)",
	"(*Tenant).WriteAnnotation":      "resultTarget names nodes, node_steps or runs with a team = ? predicate",
	"(*Tenant).WriteSummary":         "resultTarget names nodes, node_steps or runs with a team = ? predicate",
	"(*Tenant).admitWorkTx":          "reads and deletes concurrency_holders and concurrency_waiters WHERE team=?",
	"clearAdmissionLevelTx":          "deletes from concurrency_holders and concurrency_waiters WHERE team=?",
	"renewCapacityTx":                "reads and renews concurrency_holders and concurrency_waiters WHERE team=?",
	"checkCapacityMutationTx":        "reads concurrency_holders and concurrency_waiters WHERE team=?",
	"clampRunLeasesTx":               "updates a fixed list of leased tables WHERE team=?",
	"readUnclaimedUnitTx":            "selects from its own literal union over triggers, nodes and eval_units, each WHERE team=?",
	"firstEligibleRouteTx":           "selects from a claim-search subquery whose own statements the guard judges",
	"(*claimSQL).headSQL":            "selects from claim source subqueries whose own statements the guard judges",
	"(*claimSQL).alternatives":       "selects from json_each or unnest over one value",
	"(*claimSQL).source":             "selects from its own literal FROM clauses over nodes, eval_units and triggers",
	"(*claimSQL).cloudClassSQL":      "selects from a union of literal cloud sizes",
}

// safety: queue_team routes an App delivery after verification and is filtered by hand; the guard's
// predicate reader knows only team, so this table is reviewed here rather than silently skipped.
var reviewedTeamColumnTables = map[string]string{
	"github_app_deliveries": "an operator inbox keyed by delivery; queue_team is set only after the delivery verifies",
}

// Unbound SQL belongs to a reviewed Operator operation, with one narrower exception:
// a statement on an operator-owned table that carries a team column, such as a
// provider event read by its own id, may be exempted per function and table in
// reviewedOperatorTableSQL, whatever the function's receiver. A tenant-owned
// table never takes that exemption.
func TestTenantSQLScope_EveryTenantTableStatementCarriesTheKey(t *testing.T) {
	seen := map[string]bool{}
	for _, stmt := range tenantSQLStatements(t) {
		for _, problem := range unjudgeableTableSyntax(stmt.text) {
			if _, ok := reviewedRuntimeRelations[stmt.key]; ok && problem == runtimeRelationProblem {
				seen["runtime "+stmt.key] = true
				continue
			}
			t.Errorf("%s: statement in %s %s, which the scope guard cannot judge; write a plain table name and an explicit JOIN.\n\t%s", stmt.pos, stmt.key, problem, collapse(stmt.text))
		}
		tables := tenantTablesTouchedBy(stmt.text)
		if len(tables) == 0 {
			continue
		}
		if len(tables) == 1 && !slices.Contains(tenantTables, tables[0]) {
			if _, ok := reviewedOperatorTableSQL[stmt.key+"|"+tables[0]]; ok {
				seen[stmt.key+"|"+tables[0]] = true
				continue
			}
		}
		if stmt.key == "actionsTeamForeignKeyUpgrade" && preservesSchema35ActionsRows(stmt.text) {
			continue
		}
		if stmt.key == "var schemaUpgrades" && strings.Join(strings.Fields(stmt.text), " ") ==
			"INSERT INTO run_event_counters(team,run_id,event_count,event_bytes) SELECT team,id,event_count,event_bytes FROM runs WHERE event_count<>0 OR event_bytes<>0 ON CONFLICT(team,run_id) DO NOTHING" {
			continue
		}
		// safety: the schema 60 upgrade records one fixed reason on every team's settled runs inside the migration.
		if stmt.key == "var schemaUpgrades" && (stmt.text == "UPDATE runs SET code_name_unknown='the run''s plan was sealed before code was named' WHERE sealed_at IS NOT NULL" ||
			stmt.text == "UPDATE runs SET code_name_unknown='the run ended before its code was named' WHERE sealed_at IS NULL AND finished_at IS NOT NULL") {
			continue
		}
		if len(tables) == 1 && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(stmt.text)), "SELECT ") && len(unscopedSubqueries(stmt.text)) == 0 {
			if _, ok := reviewedUpgradeBackfillSQL[stmt.key+"|"+tables[0]]; ok {
				seen["backfill "+stmt.key+"|"+tables[0]] = true
				continue
			}
		}
		if scopedPlacementClockWrite(stmt.text) {
			continue
		}
		unscoped := unscopedSubqueries(stmt.text)
		if outerCarriesTeam(stmt.text) && len(unscoped) == 0 {
			continue
		}
		// The recursive graph has one shared owner; its bound output, rather
		// than each intermediate CTE row, scopes this tenant-only existence check.
		if stmt.key == "blobReachableTx" && strings.HasPrefix(stmt.text, reachableBlobsSQL) {
			output := strings.TrimPrefix(stmt.text, reachableBlobsSQL)
			if statementCarriesTeam(output) && len(unscopedSubqueries(output)) == 0 {
				continue
			}
		}
		if _, ok := reviewedClaimSearchSQL[stmt.key]; ok {
			seen[stmt.key] = true
			continue
		}
		if _, ok := reviewedForeignKeyedJoins[stmt.key]; ok {
			seen[stmt.key] = true
			continue
		}
		if _, fragment := reviewedClaimSQLFragments[stmt.key]; fragment {
			seen[stmt.key] = true
			continue
		}
		if exemptFromScope(stmt.key) {
			seen[stmt.key] = true
			continue
		}
		if len(unscoped) > 0 {
			t.Errorf("%s: statement in %s has a subquery touching %s with no team predicate of its own.\n"+
				"Scope the subquery, or add %q to reviewedUnscopedSQL with the reason it crosses teams.\n\t%s",
				stmt.pos, stmt.key, strings.Join(tenantTablesTouchedBy(unscoped[0]), ", "), stmt.key, collapse(unscoped[0]))
			continue
		}
		t.Errorf("%s: statement in %s touches %s with no team predicate.\n"+
			"Scope it, or add %q to reviewedUnscopedSQL with the reason it crosses teams.\n\t%s",
			stmt.pos, stmt.key, strings.Join(tables, ", "), stmt.key, collapse(stmt.text))
	}
	for key, why := range reviewedClaimSQLFragments {
		if !strings.HasPrefix(key, "(*claimSQL).") || why == "" || !seen[key] {
			t.Errorf("stale or unexplained claim SQL fragment %s", key)
		}
	}
	for key, why := range reviewedForeignKeyedJoins {
		if strings.TrimSpace(why) == "" || !seen[key] {
			t.Errorf("reviewedForeignKeyedJoins entry %q is stale or has no reason; delete it", key)
		}
	}
	for key, why := range reviewedOperatorTableSQL {
		if strings.TrimSpace(why) == "" || !seen[key] {
			t.Errorf("reviewedOperatorTableSQL entry %q is stale or has no reason; delete it", key)
		}
	}
	for key, why := range reviewedRuntimeRelations {
		if strings.TrimSpace(why) == "" || !seen["runtime "+key] {
			t.Errorf("reviewedRuntimeRelations entry %q is stale or has no reason; delete it", key)
		}
	}
	for key, why := range reviewedUpgradeBackfillSQL {
		if strings.TrimSpace(why) == "" || !seen["backfill "+key] {
			t.Errorf("reviewedUpgradeBackfillSQL entry %q is stale or has no reason; delete it", key)
		}
	}
	for key, why := range reviewedClaimSearchSQL {
		if strings.TrimSpace(why) == "" || !seen[key] {
			t.Errorf("reviewedClaimSearchSQL entry %q is stale or has no reason; delete it", key)
		}
	}
	for table, why := range reviewedTeamColumnTables {
		if strings.TrimSpace(why) == "" || len(tablesWithColumn("queue_team")) == 0 || !slices.Contains(tablesWithColumn("queue_team"), table) {
			t.Errorf("reviewedTeamColumnTables entry %q is stale or has no reason", table)
		}
	}
	for key, why := range reviewedUnscopedSQL {
		if !strings.HasPrefix(key, "(*Operator).") {
			t.Errorf("unscoped SQL belongs to *Operator, cannot exempt %q", key)
		}
		if strings.TrimSpace(why) == "" {
			t.Errorf("reviewedUnscopedSQL exempts %q with no reason", key)
		}
		if !seen[key] {
			t.Errorf("reviewedUnscopedSQL exempts %q, which no longer has an unscoped statement; delete the entry", key)
		}
	}
}

// safety: The outer SELECT samples a clock and counts rows touched by the placement
// write. The tenant predicate belongs to the UPDATE inside the CTE.
func scopedPlacementClockWrite(sql string) bool {
	inner, prefix := strings.CutPrefix(collapse(sql), "WITH placed AS ( ")
	inner, suffix := strings.CutSuffix(inner, " RETURNING 1 ) SELECT COUNT(*), "+postgresClockNS+" FROM placed")
	return prefix && suffix && inner == "UPDATE nodes SET placement_reason=? WHERE team=? AND run_id=? AND node_id=?" &&
		statementCarriesTeam(inner) && len(unscopedSubqueries(inner)) == 0
}

func exemptFromScope(key string) bool {
	_, ok := reviewedUnscopedSQL[key]
	return ok
}

// An exemption is only honest while the function has no team to use. A
// method on *Tenant, or one handed a Team, holding an unscoped statement
// is the port's failure mode, and an allowlist entry that survived a
// rename would hide exactly that.
func TestTenantSQLScope_AllowlistCannotCoverAScopedFunction(t *testing.T) {
	for _, stmt := range tenantSQLStatements(t) {
		if !exemptFromScope(stmt.key) {
			continue
		}
		if stmt.holdsTeam {
			t.Errorf("%s: %s has a team in scope and is exempted; "+
				"a function that can scope its statement must", stmt.pos, stmt.key)
		}
	}
}

// The guard is worthless if it parses nothing, and a change to how this
// package spells SQL could leave it matching nothing while staying green.
func TestTenantSQLScope_GuardActuallySeesTheStatements(t *testing.T) {
	stmts := tenantSQLStatements(t)
	touching := 0
	for _, stmt := range stmts {
		if len(tenantTablesTouchedBy(stmt.text)) > 0 {
			touching++
		}
	}
	if touching < 400 {
		t.Fatalf("guard found only %d statements touching tenant-owned tables out of %d parsed; "+
			"it is no longer reading this package", touching, len(stmts))
	}
}

// A statement the guard would pass and one it would fail, written here
// so the matcher's behavior is pinned rather than inferred.
func TestTenantSQLScope_MatcherAcceptsAndRefuses(t *testing.T) {
	cases := []struct {
		name  string
		sql   string
		scope bool
	}{
		{"nullable tenant", `SELECT prefix FROM capabilities WHERE COALESCE(team,'')=?`, true},
		{"qualified nullable tenant", `SELECT prefix FROM capabilities c WHERE COALESCE(c.team, '') = ?`, true},
		{"nullable tenant without predicate", `SELECT COALESCE(team,'') FROM capabilities WHERE prefix=?`, false},
		{"scoped select", `SELECT id FROM runs WHERE team = ? AND id = ?`, true},
		{"join alone", `SELECT n.id FROM nodes n JOIN runs r ON n.team=r.team`, false},
		{"excluded team", `SELECT id FROM runs WHERE team<>?`, false},
		{"nonempty team", `SELECT id FROM runs WHERE team != ''`, false},
		{"literal team", `SELECT id FROM runs WHERE team = 'someone'`, false},
		{"unbound team IN", `SELECT id FROM runs WHERE team IN (SELECT team FROM nodes)`, false},
		{"bound team IN", `SELECT id FROM runs WHERE team IN (?)`, true},
		{"unscoped select", `SELECT id FROM runs WHERE id = ?`, false},
		{"qualified predicate", `UPDATE nodes SET x = 1 WHERE nodes.team = ? AND run_id = ?`, true},
		{"comment is not a filter", `SELECT id FROM nodes -- WHERE team = ?`, false},
		{"literal is not a filter", `SELECT 'WHERE team = ?' FROM nodes`, false},
		{"assignment is not a filter", `UPDATE nodes SET team = ? WHERE id = ?`, false},
		{"sort is not a filter", `SELECT id FROM nodes ORDER BY team = ?`, false},
		{"empty tenant wildcard", `SELECT id FROM credit_grants WHERE (? = '' OR team = ?) AND reference = ?`, false},
		{"unbound alternative", `SELECT id FROM nodes WHERE team = ? OR status = ?`, false},
		{"bound alternatives", `SELECT id FROM nodes WHERE team = ? OR team = ?`, true},
		{"comment between tokens", `SELECT id FROM nodes WHERE team /* scope */ = ?`, true},
		{"insert every row bound", `INSERT INTO secrets(team,name) VALUES (?, ?), (?, ?)`, true},
		{"insert one row unbound", `INSERT INTO secrets(team,name) VALUES (?, ?), ('foreign', ?)`, false},
		{"insert select bound source", `INSERT INTO secrets(team,name) SELECT team,name FROM secrets WHERE team=?`, true},
		{"insert select unbound source", `INSERT INTO secrets(team,name) SELECT team,name FROM secrets`, false},
		{"uncorrelated EXISTS does not bind outer tenant", `SELECT id FROM nodes WHERE EXISTS (SELECT 1 FROM runs WHERE team=?)`, false},
		{"non-team IN does not bind outer tenant", `SELECT id FROM nodes WHERE status IN (SELECT status FROM runs WHERE team=?)`, false},
		{"projection is not a filter", `SELECT team = ? FROM nodes`, false},
		{"insert literal tenant", `INSERT INTO secrets(team,name) VALUES ('foreign', ?)`, false},
		{"conflict cannot bind insert tenant", `INSERT INTO secrets(team,name) VALUES ('foreign', ?) ON CONFLICT(team,name) DO UPDATE SET v=1`, false},
		{"insert with key", `INSERT INTO secrets (team, name, pipeline) VALUES (?,?,?)`, true},
		{"insert without key", `INSERT INTO secrets (name, pipeline) VALUES (?,?)`, false},
		{"conflict target without team", `INSERT INTO secrets (team, name) VALUES (?,?) ON CONFLICT (name) DO UPDATE SET v = 1`, false},
		{"conflict target with team", `INSERT INTO secrets (team, name) VALUES (?,?) ON CONFLICT (team, name) DO UPDATE SET v = 1`, true},
		{"conflict guard with team", `INSERT INTO secrets (team, name) VALUES (?,?) ON CONFLICT (name) DO UPDATE SET v = 1 WHERE secrets.team = excluded.team`, true},
		{"postgres placeholder", `SELECT id FROM runs WHERE team = $1`, true},
		{"operator table", `SELECT value FROM sparkwing_meta WHERE key = ?`, true},
		{"unscoped subquery under a scoped statement", `INSERT INTO nodes (team, run_id, x) VALUES (?, ?, (SELECT x FROM runs WHERE id = ?))`, false},
		{"bound correlated subquery", `SELECT id FROM nodes WHERE team = ? AND EXISTS (SELECT 1 FROM runs r WHERE r.team=nodes.team AND r.id=nodes.run_id)`, true},
		{"shadowed correlation", `SELECT n.id FROM nodes n WHERE n.team=? AND EXISTS (SELECT 1 FROM runs n WHERE n.team=n.team)`, false},
		{"unbound correlated subquery", `SELECT id FROM nodes WHERE EXISTS (SELECT 1 FROM runs r WHERE r.team=nodes.team AND r.id=nodes.run_id)`, false},
		{"scoped subquery", `INSERT INTO nodes (team, run_id, x) VALUES (?, ?, (SELECT x FROM runs WHERE team = ? AND id = ?))`, true},
		{"unscoped exists", `SELECT id FROM nodes WHERE team = ? AND EXISTS (SELECT 1 FROM runs r WHERE r.id = nodes.run_id)`, false},
		{"unscoped nested subquery", `SELECT id FROM nodes WHERE team = ? AND run_id IN (SELECT id FROM runs WHERE team = ? AND retry_of IN (SELECT id FROM runs WHERE id = ?))`, false},
		{"subquery deriving the team", `INSERT INTO nodes (team, run_id) VALUES ((SELECT team FROM runs WHERE id = ?), ?)`, false},
		{"predicate only in a select-list subquery", `SELECT (SELECT pipeline FROM runs WHERE runs.team = nodes.team AND runs.id = nodes.run_id) FROM nodes WHERE run_id = ?`, false},
		{"outer bound with scoped IN", `SELECT run_id FROM approvals WHERE team=? AND run_id IN (SELECT id FROM runs WHERE team=?)`, true},
		{"outer bound with scoped EXISTS", `DELETE FROM nodes WHERE team=? AND EXISTS (SELECT 1 FROM runs r WHERE r.team=nodes.team AND r.id=nodes.run_id)`, true},
		{"outer scoped IN requires its own bound team", `SELECT run_id FROM approvals WHERE resolved_at IS NULL AND run_id IN (SELECT id FROM runs WHERE team = ?)`, false},
		{"outer scoped EXISTS requires its own bound team", `DELETE FROM nodes WHERE EXISTS (SELECT 1 FROM runs r WHERE r.team = ? AND r.id = nodes.run_id)`, false},
		{"scoped subquery in a SET clause", `UPDATE nodes SET x = (SELECT x FROM runs WHERE team = ? AND id = ?) WHERE run_id = ?`, false},
		{"outer reading no table", `SELECT (SELECT SUM(amount_micro) FROM credit_grants WHERE team = ?), (SELECT SUM(amount_micro) FROM credit_charges WHERE team = ?)`, true},
		{"join on a non-team column", `SELECT s.team,s.value FROM runs r JOIN secrets s ON s.pipeline=r.pipeline WHERE r.team=?`, false},
		{"join bound through team equality", `SELECT s.value FROM runs r JOIN secrets s ON s.team=r.team AND s.pipeline=r.pipeline WHERE r.team=?`, true},
		{"join bound in WHERE", `SELECT s.value FROM runs r JOIN secrets s ON s.pipeline=r.pipeline WHERE r.team=? AND s.team=?`, true},
		{"join team named only in the projection", `SELECT s.team FROM runs r JOIN secrets s ON s.pipeline=r.pipeline WHERE r.team=? AND s.team IS NOT NULL`, false},
		{"join bound in only one alternative", `SELECT s.value FROM runs r JOIN secrets s ON s.pipeline=r.pipeline WHERE r.team=? AND (s.team=r.team OR s.shared=1)`, false},
		{"comma join", `SELECT s.value FROM runs r, secrets s WHERE r.team=? AND s.pipeline=r.pipeline`, false},
		{"join inside a subquery", `SELECT id FROM nodes WHERE team=? AND run_id IN (SELECT r.id FROM runs r JOIN secrets s ON s.pipeline=r.pipeline WHERE r.team=?)`, false},
		{"insert select from a join", `INSERT INTO secrets(team,name) SELECT r.team,s.name FROM runs r JOIN secrets s ON s.pipeline=r.pipeline WHERE r.team=?`, false},
		{"parenthesis in a literal", `SELECT id FROM runs WHERE team = ? AND note = '(' AND id IN (SELECT run_id FROM nodes WHERE team = ?)`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			unscoped := len(tenantTablesTouchedBy(c.sql)) > 0 &&
				(!outerCarriesTeam(c.sql) || len(unscopedSubqueries(c.sql)) > 0)
			if unscoped == c.scope {
				t.Errorf("sql %q: guard says scoped=%v, want %v", c.sql, !unscoped, c.scope)
			}
		})
	}
}

type sqlStatement struct {
	key       string
	pos       string
	text      string
	holdsTeam bool
}

func unjudgeableTableSyntax(sql string) []string {
	tokens := scopeTokens(sql)
	_, out := sqlRelations(tokens)
	if commaJoined(tokens) {
		out = append(out, "joins tables with a comma")
	}
	return out
}

// safety: discovery and refusal share this fail-closed reader: after FROM, JOIN, INTO, UPDATE or USING
// (and ONLY) it accepts a plain table, a subquery, an INTO column list, information_schema, or a clause
// word, comma or parenthesis; every other form, including a relation built at run time, is refused.
func sqlRelations(tokens []string) (tables, problems []string) {
	for i := 0; i+1 < len(tokens); i++ {
		switch tokens[i] {
		case "from", "join", "into", "update", "using":
		default:
			continue
		}
		if tokens[i] == "from" && i > 0 && tokens[i-1] == "distinct" || tokens[i] == "update" && i > 0 && slices.Contains([]string{"do", "before", "after"}, tokens[i-1]) {
			continue
		}
		j := i + 1
		if tokens[j] == "only" && j+1 < len(tokens) {
			j++
		}
		next, after := tokens[j], ""
		if j+1 < len(tokens) {
			after = tokens[j+1]
		}
		switch {
		case next == "(" && (slices.Contains([]string{"select", "with", "values", ")"}, after) || tokens[i] == "into" && scopeIdentRe.MatchString(after) && j+2 < len(tokens) && (tokens[j+2] == "," || tokens[j+2] == ")")):
		case next == runtimeFragment || next == "(" && after == runtimeFragment:
			problems = append(problems, runtimeRelationProblem)
		case slices.Contains(sqlClauseWords, next) || next == ")" || next == ",":
		case next == "information_schema" && after == ".":
		case scopeIdentRe.MatchString(next) && after != "." && !slices.Contains(sqlRelationModifiers, next):
			tables = append(tables, next)
		default:
			problems = append(problems, "names a relation as "+strings.Join(tokens[i:min(j+3, len(tokens))], " "))
		}
	}
	return tables, problems
}

// safety: these words modify a relation rather than name one; the reader does not interpret them.
var sqlRelationModifiers = []string{"or", "lateral", "natural", "recursive"}

// safety: the flattener leaves a clause word where it dropped an unresolved fragment, so the word is
// not a relation to refuse. Nothing judges that fragment: a table name or WHERE clause built at run
// time escapes this guard and needs review where it is built.
var sqlClauseWords = []string{"where", "join", "left", "inner", "cross", "on", "as", "set", "order", "group", "limit", "union", "returning", "select", "values", "default"}

var scopeIdentRe = regexp.MustCompile(`^[a-z_][a-z0-9_$]*$`)

// safety: a comma at the FROM clause's own depth is a join, however the tables before it were joined.
func commaJoined(tokens []string) bool {
	inFrom := []bool{false}
	for i, token := range tokens {
		top := len(inFrom) - 1
		switch token {
		case "(":
			inFrom = append(inFrom, false)
		case ")":
			if top > 0 {
				inFrom = inFrom[:top]
			}
		case "from", "using":
			distinct := token == "from" && i > 0 && tokens[i-1] == "distinct"
			inFrom[top] = !distinct
		case "where", "group", "order", "limit", "having", "union", "intersect", "except", "returning", "window", "select", "set", "do", "values", ";":
			inFrom[top] = false
		case ",":
			if inFrom[top] {
				return true
			}
		}
	}
	return false
}

func tenantTablesTouchedBy(sql string) []string {
	out := statementTables(sql, teamColumnTables())
	slices.Sort(out)
	return out
}

// safety: every tenant relation a query names must be pinned to the tenant by a WHERE or ON predicate, directly or
// by equality with one already pinned; a comparison in a projection pins nothing. Subqueries are judged on their own.
func statementCarriesTeam(sql string) bool {
	return scopeBound(scopeTokens(sql), nil)
}

// safety: an outer predicate says nothing about a subquery reading another tenant table by a bare id, and
// a predicate inside a subquery says nothing about the outer rows, so the statement and each parenthesized
// SELECT are judged on their own text. A team derived from an unbound identity still crosses tenants.
func unscopedSubqueries(sql string) []string {
	return unscopedSQLQueries(sql, nil, false)
}

var tableAliasRe = regexp.MustCompile(`(?is)\b(?:FROM|JOIN|UPDATE|INTO)\s+([a-z_][a-z0-9_]*)(?:\s+(?:AS\s+)?([a-z_][a-z0-9_]*))?`)

// Correlation inherits scope only from an enclosing query with a bound team.
func unscopedSQLQueries(sql string, parents []string, check bool) []string {
	parts := splitSubqueries(sql)
	local := queryTeamReferences(parts.outer)
	parents = slices.DeleteFunc(slices.Clone(parents), func(ref string) bool { return slices.Contains(local, ref) })
	bound := scopeBound(scopeTokens(parts.outer), parents)
	var out []string
	if check && len(tenantTablesTouchedBy(parts.outer)) > 0 && !bound {
		out = append(out, parts.outer)
	}
	refs := slices.Clone(parents)
	if bound {
		refs = append(refs, local...)
	}
	for _, sub := range parts.subs {
		out = append(out, unscopedSQLQueries(sub, refs, true)...)
	}
	return out
}

func queryTeamReferences(sql string) []string {
	var refs []string
	for _, m := range tableAliasRe.FindAllStringSubmatch(sql, -1) {
		if m[2] != "" && !slices.Contains([]string{"where", "join", "left", "right", "inner", "on", "set", "order", "group", "union", "indexed"}, strings.ToLower(m[2])) {
			refs = append(refs, strings.ToLower(m[2])+".team")
		} else {
			refs = append(refs, strings.ToLower(m[1])+".team")
		}
	}
	return refs
}

// Every outer query must bind its own tenant. A subquery cannot supply that
// predicate, regardless of its projection, correlation or position.
func outerCarriesTeam(sql string) bool {
	outer := splitSubqueries(sql).outer
	return len(tenantTablesTouchedBy(outer)) == 0 || statementCarriesTeam(outer)
}

var subqueryStartRe = regexp.MustCompile(`(?is)^\s*(?:SELECT|WITH)\b`)

type splitSQL struct {
	outer string
	subs  []string
}

// safety: skips quoted literals, because a parenthesis inside a string is
// not one of the statement's and would misalign every span after it.
func splitSubqueries(sql string) splitSQL {
	type span struct{ from, to int }
	var open []int
	var spans []span
	inQuote := false
	for i := 0; i < len(sql); i++ {
		switch c := sql[i]; {
		case c == '\'':
			inQuote = !inQuote
		case inQuote:
		case c == '(':
			open = append(open, i)
		case c == ')' && len(open) > 0:
			from := open[len(open)-1] + 1
			open = open[:len(open)-1]
			if subqueryStartRe.MatchString(sql[from:i]) {
				spans = append(spans, span{from, i})
			}
		}
	}
	outer := []byte(sql)
	var out splitSQL
	for _, sp := range spans {
		nested := slices.ContainsFunc(spans, func(o span) bool { return o.from < sp.from && o.to > sp.to })
		if nested {
			continue
		}
		text := sql[sp.from:sp.to]
		out.subs = append(out.subs, text)
		fill := byte(' ')
		for j := sp.from; j < sp.to; j++ {
			outer[j] = fill
		}
	}
	out.outer = string(outer)
	return out
}

// safety: substitutes the package-level constants holding statement
// fragments, because a statement assembled by concatenation has to be
// judged whole or its appended team predicate is invisible.
func tenantSQLStatements(t *testing.T) []sqlStatement {
	t.Helper()
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files[name] = f
	}
	if len(files) == 0 {
		t.Fatal("no source files parsed; the guard would pass vacuously")
	}

	consts := map[string]string{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if text, ok := flattenSQL(vs.Values[i], nil); ok {
							consts[name.Name] = text
						}
					}
				}
			}
		}
	}

	var out []sqlStatement
	for name, f := range files {
		names := append(sortedFileNames(f), packageLevelSQL(f)...)
		for _, fn := range names {
			ast.Inspect(fn.node, func(n ast.Node) bool {
				expr, ok := n.(ast.Expr)
				if !ok {
					return true
				}
				texts, ok := flattenSQLVariants(expr, consts)
				if !ok || !looksLikeSQL(texts[0]) {
					return true
				}
				for _, text := range texts {
					out = append(out, sqlStatement{
						key:       fn.key,
						pos:       name + ":" + strconv.Itoa(fset.Position(expr.Pos()).Line),
						text:      text,
						holdsTeam: fn.holdsTeam,
					})
				}
				return false
			})
		}
	}
	return out
}

type namedFunc struct {
	key       string
	node      ast.Node
	holdsTeam bool
}

func sortedFileNames(f *ast.File) []namedFunc {
	var out []namedFunc
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		out = append(out, namedFunc{key: funcKey(fn), node: fn.Body, holdsTeam: funcHoldsTeam(fn)})
	}
	return out
}

// safety: a statement built inside a package-level function or composite literal runs like any other,
// so it is judged; a bare string constant is a fragment, judged where a function concatenates it.
func packageLevelSQL(f *ast.File) []namedFunc {
	var out []namedFunc
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, value := range vs.Values {
				if call, ok := value.(*ast.CallExpr); ok && strings.HasPrefix(exprString(call.Fun), "regexp.") {
					continue
				}
				switch value.(type) {
				case *ast.CallExpr, *ast.CompositeLit, *ast.FuncLit:
					out = append(out, namedFunc{key: "var " + vs.Names[0].Name, node: value})
				}
			}
		}
	}
	return out
}

// safety: the receiver is part of the key because moving a method from
// *Store to *Tenant is how a family ports, and a key on the bare name
// would follow it across and keep exempting it.
func funcKey(fn *ast.FuncDecl) string {
	name := fn.Name.Name
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return name
	}
	return "(" + exprString(fn.Recv.List[0].Type) + ")." + name
}

func funcHoldsTeam(fn *ast.FuncDecl) bool {
	if fn.Recv != nil && len(fn.Recv.List) > 0 && strings.Contains(exprString(fn.Recv.List[0].Type), "Tenant") {
		return true
	}
	for _, p := range fn.Type.Params.List {
		if exprString(p.Type) == "Team" {
			return true
		}
	}
	return false
}

func exprString(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.StarExpr:
		return "*" + exprString(v.X)
	case *ast.SelectorExpr:
		return exprString(v.X) + "." + v.Sel.Name
	default:
		return ""
	}
}

// safety: a fragment it cannot resolve becomes a space, because an unresolvable call is not a team
// predicate; one that names a relation becomes runtimeFragment, which sqlRelations refuses.
func flattenSQL(e ast.Expr, consts map[string]string) (string, bool) {
	return flattenSQLRepeats(e, consts, true)
}

// safety: strings.Repeat may repeat its fragment zero times, so a statement is judged once with every repeated
// fragment present and once with all of them absent, and both texts must carry the team.
func flattenSQLVariants(e ast.Expr, consts map[string]string) ([]string, bool) {
	with, ok := flattenSQLRepeats(e, consts, true)
	if !ok {
		return nil, false
	}
	if without, _ := flattenSQLRepeats(e, consts, false); without != with {
		return []string{with, without}, true
	}
	return []string{with}, true
}

func flattenSQLRepeats(e ast.Expr, consts map[string]string, repeats bool) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(v.Value)
		if err != nil {
			return "", false
		}
		return s, true
	case *ast.Ident:
		if consts == nil {
			return "", false
		}
		s, ok := consts[v.Name]
		return s, ok
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return "", false
		}
		left, lok := flattenSQLRepeats(v.X, consts, repeats)
		right, rok := flattenSQLRepeats(v.Y, consts, repeats)
		if !lok && !rok {
			return "", false
		}
		if !rok && relationSlotRe.MatchString(left) {
			right = runtimeFragment
		}
		return left + " " + right, true
	case *ast.ParenExpr:
		return flattenSQLRepeats(v.X, consts, repeats)
	case *ast.CallExpr:
		// safety: a repeated fragment is judged by its template, so repeated insert rows cannot drift from the first.
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Repeat" && len(v.Args) == 2 {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "strings" {
				if !repeats {
					return "", true
				}
				return flattenSQLRepeats(v.Args[0], consts, repeats)
			}
		}
		// safety: these claimSQL helpers render a table function over one value, never a stored relation; only a
		// call on the claimSQL receiver q is trusted, so a same-named helper elsewhere is still judged.
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"array", "indexed", "alternatives"}, sel.Sel.Name) {
			if recv, ok := sel.X.(*ast.Ident); ok && recv.Name == "q" {
				return "json_each", true
			}
		}
	}
	return "", false
}

var sqlVerbRe = regexp.MustCompile(`(?is)\b(SELECT|INSERT\s+INTO|UPDATE|DELETE\s+FROM)\b`)

const (
	runtimeFragment        = "runtime_fragment"
	runtimeRelationProblem = "names a relation built at run time"
)

var relationSlotRe = regexp.MustCompile(`(?is)\b(FROM|JOIN|INTO|UPDATE|USING)\s*\(?\s*$`)

func looksLikeSQL(s string) bool { return sqlVerbRe.MatchString(s) }

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestTenantSQLScope_JudgesRepeatedFragments(t *testing.T) {
	consts := map[string]string{"row": `(?,?)`, "foreignRow": `('foreign',?)`}
	for src, scoped := range map[string]bool{
		"`INSERT INTO secrets(team,name) VALUES ` + row + strings.Repeat(`,`+row, n)":          true,
		"`INSERT INTO secrets(team,name) VALUES (?,?)` + strings.Repeat(`,('foreign',?)`, n)":  false,
		"`INSERT INTO secrets(team,name) VALUES ` + row + strings.Repeat(`,`+foreignRow, n)":   false,
		"`INSERT INTO secrets(team,name) VALUES ` + foreignRow + strings.Repeat(`,`+row, n)":   false,
		"`SELECT id FROM runs WHERE id = ?` + strings.Repeat(` AND team = ?`, n)":              false,
		"`SELECT id FROM runs WHERE team = ? AND id = ?` + strings.Repeat(` AND team = ?`, n)": true,
	} {
		expr, err := parser.ParseExpr(src)
		if err != nil {
			t.Fatal(err)
		}
		texts, _ := flattenSQLVariants(expr, consts)
		got := len(texts) > 0
		for _, text := range texts {
			got = got && outerCarriesTeam(text) && len(unscopedSubqueries(text)) == 0
		}
		if got != scoped {
			t.Errorf("%s flattened to %q: scoped=%v, want %v", src, texts, got, scoped)
		}
	}
}

// Syntax this guard's matcher cannot judge is refused rather than passed.
func TestTenantSQLScope_RefusesUnjudgeableSyntax(t *testing.T) {
	for _, c := range []struct {
		sql     string
		refused bool
	}{
		{`SELECT r.id FROM runs r, nodes n WHERE r.team=?`, true},
		{`SELECT 1 FROM sparkwing_meta m, runs r`, true},
		{`SELECT 1 FROM runs r JOIN nodes n ON n.run_id=r.id, approvals a WHERE r.team=?`, true},
		{`SELECT id FROM "runs" WHERE id=?`, true},
		{`SELECT id FROM main.runs WHERE id=?`, true},
		{"SELECT id FROM `runs` WHERE id=?", true},
		{`SELECT a, b FROM runs WHERE team=? AND id IN (?, ?)`, false},
		{`SELECT x IS DISTINCT FROM y, z FROM runs WHERE team=?`, false},
		{`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema()`, false},
		{`SELECT n.id FROM nodes n JOIN clock ON TRUE WHERE n.team=?`, false},
		{`SELECT id FROM ONLY "runs" WHERE id=?`, true},
		{`SELECT id FROM (runs) WHERE id=?`, true},
		{`SELECT id FROM (SELECT id FROM runs WHERE team=?) r`, false},
		{`SELECT id FROM ("runs") WHERE id=?`, true},
		{`SELECT id FROM ((runs)) WHERE id=?`, true},
		{`UPDATE OR IGNORE runs SET status=? WHERE id=?`, true},
		{`INSERT OR REPLACE INTO runs(team,id) VALUES (?,?)`, false},
		{`INSERT INTO runs(team,id) VALUES (?,?) ON CONFLICT(team,id) DO UPDATE SET id=excluded.id`, false},
	} {
		if got := len(unjudgeableTableSyntax(c.sql)) > 0; got != c.refused {
			t.Errorf("%q: refused=%v, want %v", c.sql, got, c.refused)
		}
	}
	for src, refused := range map[string]bool{
		"`SELECT id FROM ` + table + ` WHERE id=?`":           true,
		"`SELECT id FROM (` + query + `) waiting`":            true,
		"`SELECT 1 FROM ` + q.array(v, `x`)":                  false,
		"`SELECT id FROM runs WHERE team=? AND ` + condition": false,
	} {
		expr, err := parser.ParseExpr(src)
		if err != nil {
			t.Fatal(err)
		}
		text, _ := flattenSQL(expr, nil)
		if got := len(unjudgeableTableSyntax(text)) > 0; got != refused {
			t.Errorf("%s: refused=%v, want %v", src, got, refused)
		}
	}
	for _, sql := range []string{`SELECT SUM(amount_micro) FROM ((credit_grants)) WHERE team=?`, `UPDATE OR IGNORE credit_grants SET created_by=? WHERE team=?`} {
		if statementTables(sql, []string{"credit_grants"}) == nil && len(unjudgeableTableSyntax(sql)) == 0 {
			t.Errorf("%q hid a money table from discovery without being refused", sql)
		}
	}
	if got := tenantTablesTouchedBy(`UPDATE ONLY runs SET status=? WHERE id=?`); !slices.Contains(got, "runs") {
		t.Errorf("ONLY hid runs from the guard: %v", got)
	}
	if got := statementTables(`SELECT SUM(amount_micro) FROM ONLY credit_grants WHERE team=?`, []string{"credit_grants"}); !slices.Contains(got, "credit_grants") {
		t.Errorf("ONLY hid a money table from discovery: %v", got)
	}
	if got := tenantTablesTouchedBy(`DELETE FROM sparkwing_meta USING runs WHERE runs.id=?`); !slices.Contains(got, "runs") {
		t.Errorf("DELETE ... USING hid runs from the guard: %v", got)
	}
	for _, table := range []string{"payment_events", "audit_events", "capabilities", "sessions"} {
		if !slices.Contains(teamColumnTables(), table) {
			t.Errorf("operator table %s carries a team column and must be judged", table)
		}
	}
	found := false
	for _, stmt := range tenantSQLStatements(t) {
		found = found || stmt.key == "var computeLimitsSQL"
	}
	if !found {
		t.Error("the guard no longer reads SQL built in package-level initializers")
	}
}

// safety: the migration copies all teams, but must retain every selected column and the source team verbatim.
func preservesSchema35ActionsRows(query string) bool {
	tokens := scopeTokens(query)
	table, columns, tail := scopeInsert(tokens)
	if table != "github_actions_approvals" && table != "github_actions_dispatches" {
		return false
	}
	if len(tail) < 4 || tail[0] != "select" {
		return false
	}
	from := slices.Index(tail, "from")
	if from < 0 || from+2 != len(tail) || tail[from+1] != table+"_schema35" {
		return false
	}
	fields := scopeParts(tail[1:from], ",")
	if len(fields) != len(columns) {
		return false
	}
	team := false
	for i, column := range columns {
		if len(column) != 1 || !slices.Equal(column, fields[i]) {
			return false
		}
		team = team || column[0] == "team"
	}
	return team
}

func TestSchema35ActionsCopyRetainsTeamAndColumns(t *testing.T) {
	for _, test := range []struct {
		query string
		want  bool
	}{
		{`INSERT INTO github_actions_approvals(team,approval_id) SELECT team,approval_id FROM github_actions_approvals_schema35`, true},
		{`INSERT INTO github_actions_approvals(team,approval_id) SELECT other_team,approval_id FROM github_actions_approvals_schema35`, false},
		{`INSERT INTO github_actions_approvals(team,approval_id) SELECT team,approval_id FROM github_actions_approvals_schema35 WHERE team=?`, false},
		{`INSERT INTO github_actions_dispatches(receipt) SELECT receipt FROM github_actions_dispatches_schema35`, false},
		{`INSERT INTO github_actions_approvals(team,approval_id) SELECT team,approval_id FROM github_actions_dispatches_schema35`, false},
	} {
		if got := preservesSchema35ActionsRows(test.query); got != test.want {
			t.Errorf("%s: got %v", test.query, got)
		}
	}
}

// The guard cannot read a team spliced into the shared predicate, so the rendered team-wide existence check must
// bind the team-wide claimant's own team in every branch.
func TestEmptyPollExistenceCheckScopesEveryBranchToTheTeam(t *testing.T) {
	query, _ := claimableUnitQueuedSQL("x", []capability.UnitKind{capability.UnitNode, capability.UnitEval, capability.UnitTrigger, capability.UnitPlan})
	if unscoped := unscopedSubqueries(query); len(unscoped) > 0 {
		t.Fatalf("the existence check has unscoped branches %q:\n%s", unscoped, collapse(query))
	}
}

func TestPlacementClockScopeJudgesTheInnerWrite(t *testing.T) {
	const scoped = `WITH placed AS ( UPDATE nodes SET placement_reason=? WHERE team=? AND run_id=? AND node_id=? RETURNING 1 )
 SELECT COUNT(*), ` + postgresClockNS + ` FROM placed`
	if !scopedPlacementClockWrite(scoped) {
		t.Fatal("the scoped placement-clock write was not recognized")
	}
	for _, sql := range []string{
		strings.Replace(scoped, "team=? AND ", "", 1),
		strings.Replace(scoped, "placement_reason=?", "placement_reason=?,spec_hash=?", 1),
	} {
		if scopedPlacementClockWrite(sql) {
			t.Fatalf("the placement-clock guard accepted an unreviewed write: %s", sql)
		}
	}
}
