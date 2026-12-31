package main

import (
	"reflect"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/cronspec"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"

	wire "github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
)

type wireOperation struct {
	summary    string
	request    reflect.Type
	response   reflect.Type
	parameters []any
	variants   []reflect.Type
	selector   reflect.Type
	collection string
	headers    schema
	responses  schema
}

func operation(summary string, request, response any, parameters ...any) wireOperation {
	return wireOperation{summary: summary, request: reflect.TypeOf(request), response: reflect.TypeOf(response), parameters: parameters}
}

func query(name, kind string) schema {
	return schema{"in": "query", "name": name, "schema": schema{"type": kind}}
}

func wireOperations() map[string]wireOperation {
	result := map[string]wireOperation{
		"GET /api/v1/me/deletion":                                 operation("Preview account deletion and its exact team scope", nil, wire.AccountDeletionPreview{}),
		"DELETE /api/v1/me":                                       operation("Delete your own account and confirmed sole-member teams", wire.AccountDeletionRequest{}, wire.AccountDeletionResult{}),
		"GET /api/status":                                         operation("Read team pipeline and operational health in the Wing status shape", nil, wire.WingStatus{}),
		"GET /api/v1/pipelines/{name}/latest":                     operation("Read the latest authorized pipeline run", nil, wire.LatestRun{}, query("status", "string"), query("max_age", "string"), query("from_any_run", "boolean"), query("from_proven_run", "boolean"), query("job", "string")),
		"GET /api/v1/operator/warm-capacity":                      operation("Read warm capacity policies and start metrics", nil, wire.WarmCapacity{}),
		"PUT /api/v1/operator/warm-capacity":                      operation("Set one hardware class warm capacity policy", wire.WarmCapacitySettings{}, wire.WarmCapacity{}),
		"GET /api/v1/overflow":                                    operation("Read the account overflow allowance", nil, wire.OverflowControl{}),
		"PUT /api/v1/overflow":                                    operation("Set the account overflow allowance", wire.OverflowControlWrite{}, wire.OverflowControl{}),
		"GET /api/v1/operator/health":                             operation("Read the deployment's full health", nil, wire.OperatorHealth{}),
		"GET /api/v1/operator/limits":                             operation("Read deployment operational guards", nil, wire.OperatorLimits{}),
		"PUT /api/v1/operator/limits":                             operation("Set deployment operational guards", wire.OperatorLimitsWrite{}, wire.OperatorLimits{}),
		"PUT /api/v1/operator/object-store/settings":              operation("Replace storage settings or update the supplied retention windows", wire.StorageSettingsWrite{}, wire.StorageSettings{}),
		"GET /api/v1/operator/object-store/breaker":               operation("Read object-store request budgets", nil, wire.ObjectStoreBreaker{}),
		"POST /api/v1/operator/object-store/reset-breaker":        operation("Reset object-store request budgets", nil, wire.ObjectStoreBreaker{}),
		"POST /api/v1/runs":                                       operation("Create a run", wire.CreateRunRequest{}, wire.CreateRunResponse{}),
		"GET /api/v1/runs":                                        operation("List runs", nil, wire.RunPage{}),
		"GET /api/v1/runs/{run}":                                  operation("Read public run detail", nil, wire.RunDetail{}),
		"DELETE /api/v1/runs/{run}":                               operation("Delete a run", nil, nil),
		"GET /api/v1/runs/{run}/snapshot":                         operation("Read private scheduling state", nil, wire.ScheduleSnapshot{}),
		"GET /api/v1/runs/{run}/receipt":                          operation("Read a run receipt", nil, wire.Receipt{}),
		"GET /api/v1/runs/{run}/attempts":                         operation("Read public retry history", nil, wire.RunPage{}),
		"GET /api/v1/runs/{run}/steps":                            operation("Read run steps", nil, wire.RunSteps{}),
		"GET /api/v1/runs/{run}/jobs/{job}":                       operation("Read a public job and its execution location", nil, wire.DebugJob{}),
		"GET /api/v1/runs/{run}/jobs/{job}/debug-pause":           operation("Read a public job pause", nil, wire.DebugPauseResult{}),
		"POST /api/v1/runs/{run}/plan":                            operation("Accept a sealed plan", wire.PlanSubmission{}, wire.PlanAccepted{}),
		"POST /api/v1/runs/{run}/finish":                          operation("Finish an owned run", wire.FinishRequest{}, wire.Applied{}),
		"POST /api/v1/runs/{run}/cancel":                          operation("Request run cancellation", wire.CancelRequest{}, wire.Applied{}),
		"POST /api/v1/runs/{run}/retry":                           operation("Retry a sealed run", wire.RetryRequest{}, wire.CreateRunResponse{}),
		"POST /api/v1/claims/{claim}/heartbeat":                   operation("Renew a claim", wire.RenewalRequest{}, wire.RenewalResponse{}),
		"POST /api/v1/claims/exchange":                            operation("Exchange a one-use bootstrap", nil, wire.ExchangeResponse{}),
		"POST /api/v1/runs/{run}/jobs/{job}/transition":           operation("Apply a fenced job transition", wire.JobTransitionRequest{}, wire.Applied{}),
		"POST /api/v1/runs/{run}/jobs/{job}/expansion":            operation("Accept a generated expansion", wire.ExpansionSubmission{}, wire.ExpansionAccepted{}),
		"POST /api/v1/runs/{run}/jobs/{job}/cancel":               operation("Request job cancellation", wire.CancelRequest{}, wire.Applied{}),
		"GET /api/v1/runs/{run}/jobs/{job}/failure":               operation("Read an authorized persisted failure", nil, (*nodewire.JobFailure)(nil), query("generation", "integer")),
		"GET /api/v1/runs/{run}/logs":                             operation("Read persisted run logs", nil, wire.LogPage{}),
		"GET /api/v1/runs/{run}/jobs/{job}/logs":                  operation("Read persisted job logs", nil, wire.LogPage{}),
		"GET /api/v1/runs/{run}/logs/search":                      operation("Search persisted run logs", nil, wire.LogPage{}),
		"GET /api/v1/runs/grep":                                   operation("Search logs across runs", nil, wire.LogSearchPage{}),
		"GET /api/v1/approvals":                                   operation("List pending approvals", nil, wire.Approvals{}),
		"GET /api/v1/runs/{run}/approvals":                        operation("Read run approvals", nil, wire.Approvals{}),
		"POST /api/v1/runs/{run}/approvals/{job}":                 operation("Resolve an approval", wire.ApprovalDecision{}, wire.ApprovalResult{}),
		"POST /api/v1/runs/{run}/jobs/{job}/annotations":          operation("Add a job annotation", wire.AnnotationWrite{}, nil),
		"POST /api/v1/runs/{run}/jobs/{job}/steps/annotations":    operation("Add a step annotation", wire.AnnotationWrite{}, nil),
		"GET /api/v1/sizing":                                      operation("List pipeline sizing", nil, wire.SizingPage{}, query("pipeline", "string")),
		"GET /api/v1/sizing/explain":                              operation("Explain how a pipeline's sizing was resolved", nil, wire.SizingExplanation{}, query("pipeline", "string")),
		"GET /api/v1/pipelines/{name}/sizing":                     operation("Read one pipeline or job sizing record", nil, wire.PipelineProfile{}, query("job", "string")),
		"GET /api/v1/pools":                                       operation("List reserved pools and rules", nil, wire.Pools{}),
		"POST /api/v1/pools/{pool}/rules":                         operation("Add a pool rule", wire.PoolRuleWrite{}, wire.PoolRuleResult{}),
		"DELETE /api/v1/pools/{pool}/rules/{rule}":                operation("Remove a pool rule", nil, wire.PoolRuleDeletion{}),
		"GET /api/v1/secrets":                                     operation("List secret metadata", nil, wire.Secrets{}),
		"POST /api/v1/secrets":                                    operation("Write a secret or variable", wire.SecretWrite{}, wire.SecretWritten{}),
		"GET /api/v1/secrets/{name}":                              operation("Read an authorized secret value", nil, wire.SecretValue{}, query("run", "string"), query("repo", "string"), query("pipeline", "string")),
		"DELETE /api/v1/secrets/{name}":                           operation("Delete an exact secret row", nil, nil, query("repo", "string"), query("pipeline", "string")),
		"POST /api/v1/secrets/rotate":                             operation("Rotate encrypted secrets", wire.SecretRotationRequest{}, wire.SecretRotation{}),
		"GET /api/v1/subscriptions":                               operation("List run event subscriptions", nil, wire.Subscriptions{}),
		"POST /api/v1/subscriptions":                              operation("Create a run event subscription", wire.SubscriptionWrite{}, wire.SubscriptionSecret{}),
		"GET /api/v1/subscriptions/{subscription}":                operation("Read a run event subscription", nil, wire.Subscription{}),
		"DELETE /api/v1/subscriptions/{subscription}":             operation("Delete a run event subscription", nil, wire.SubscriptionDeletion{}),
		"POST /api/v1/subscriptions/{subscription}/rotate-secret": operation("Replace a subscription's signing secret", nil, wire.SubscriptionSecret{}),
		"GET /api/v1/runners":                                     operation("List granted runner observations", nil, wire.Runners{}),
		"GET /api/v1/schedules":                                   operation("List schedules and health", nil, wire.ScheduleOverview{}, query("all", "boolean"), query("next", "integer")),
		"GET /api/v1/schedules/{schedule}":                        operation("Read a schedule and fire history", nil, wire.DetailView{}, query("fires", "integer"), query("next", "integer")),
		"DELETE /api/v1/schedules/{schedule}":                     operation("Delete a schedule", nil, wire.ScheduleDeletion{}),
		"POST /api/v1/schedules/{schedule}/pause":                 operation("Pause a schedule", nil, wire.ScheduleEnvelope{}),
		"POST /api/v1/schedules/{schedule}/resume":                operation("Resume a schedule", nil, wire.ScheduleEnvelope{}),
		"PUT /api/v1/schedules/{schedule}/override":               operation("Replace a schedule override", cronspec.Override{}, wire.ScheduleEnvelope{}),
		"DELETE /api/v1/schedules/{schedule}/override":            operation("Reset a schedule override", nil, wire.ScheduleEnvelope{}),
		"POST /api/v1/schedules/{schedule}/run":                   operation("Trigger a scheduled run", nil, wire.ScheduleRun{}),
		"PUT /api/v1/schedules/repos":                             operation("Register repository schedules", wire.ScheduleRepoRequest{}, wire.ScheduleRepoWritten{}),
		"DELETE /api/v1/schedules/repos":                          operation("Remove repository schedules", nil, wire.ScheduleRepoDeletion{}, query("repo_url", "string")),
		"GET /api/v1/queue":                                       operation("Read admission state", nil, wingwire.QueueState{}),
		"GET /api/v1/queue/groups/{group}":                        operation("Read a concurrency group", nil, wire.QueueGroup{}),
		"POST /api/v1/repositories/resolve":                       operation("Resolve repository identity through team source access", wire.RepositoryResolveRequest{}, runspec.Repository{}),
		"POST /api/v1/data/source":                                operation("Reserve a source snapshot upload", wire.SourceUploadRequest{}, wire.DataUploadTicket{}),
		"POST /api/v1/data/source/{upload}/commit":                operation("Commit a verified source snapshot", struct{}{}, wire.DataReceipt{}),
		"POST /api/v1/data/upload":                                operation("Reserve an object upload", wire.DataUploadRequest{}, wire.DataUploadTicket{}),
		"POST /api/v1/data/commit":                                operation("Commit verified uploaded bytes", wire.DataCommitRequest{}, wire.DataReceipt{}),
		"POST /api/v1/data/download":                              operation("Sign an authorized object download", wire.DataDownloadRequest{}, wire.DataSignedTransfer{}),
		"POST /api/v1/data/has-many":                              operation("Read authorized object presence", wire.DataHasManyRequest{}, wire.DataPresence{}),
		"POST /node/v1/masks":                                     operation("Register a mask across host sinks", nodewire.MaskRequest{}, nodewire.ServiceAcknowledged{}),
		"POST /node/v1/annotations":                               operation("Write a masked annotation", nodewire.AnnotationRequest{}, nodewire.ServiceAcknowledged{}),
		"POST /node/v1/summary":                                   operation("Write a masked summary", nodewire.SummaryRequest{}, nodewire.ServiceAcknowledged{}),
	}
	result["GET /api/v1/operator/teams"] = operation("List teams", nil, nil, query("q", "string"))
	result["POST /api/v1/operator/teams"] = operation("Create a team and its first administrator", wire.OperatorTeamCreate{}, wire.OperatorTeamCreated{})
	result["POST /api/v1/operator/teams/{team}/admin-credentials"] = operation("Issue a fresh administrator credential for a team nobody signs in to", wire.OperatorTeamAdminReissue{}, wire.OperatorTeamAdminReissued{})
	result["POST /api/v1/runs/{run}/local-host/nodes/{job}/debug-pause"] = operation("Follow a sealed debug boundary under the live owner award", localhostwire.LocalDebugPause{}, localhostwire.LocalDebugPauseState{})
	result["POST /api/v1/runs/{run}/local-host/may-start"] = operation("Ask to start a job under its current award", localhostwire.LocalCapacityRequest{}, runstate.AcquireSlotResponse{})
	result["POST /api/v1/runs/{run}/local-host/release-evaluation"] = operation("Release source expansion under plan admission", localhostwire.LocalEvaluationRelease{}, runstate.Applied{})
	result["GET /api/v1/runs/{run}/local-host/job-durations"] = operation("Read recent local durations of the run's jobs", nil, localhostwire.LocalJobDurations{})
	result["POST /api/v1/runs/{run}/local-host/relinquish-start"] = operation("Relinquish a provisional burst job award", localhostwire.LocalCapacityRequest{}, nil)
	reconcile := operation("Reconcile persisted job execution", wire.ReconcileRequest{}, wire.ReconcileResponse{},
		schema{"in": "header", "name": wire.ReconcileAwardRequestHeader, "schema": schema{"type": "string", "enum": []string{wire.ReconcileFenceFormat}}, "description": "An owner that needs only the job lease fence may request this format. Without a supported format, the controller returns the full claim."})
	reconcile.headers = schema{wire.ReconcileAwardResponseHeader: schema{"schema": schema{"type": "string", "enum": []string{wire.ReconcileFenceFormat}}, "description": "Informational marker for an execution award returned in the fence field. Clients select the award format from the response body."}}
	result["POST /api/v1/runs/{run}/jobs/{job}/reconcile"] = reconcile
	result["POST /api/v1/launcher/sync"] = operation("Reconcile observed launcher jobs", wire.LauncherSyncRequest{}, wire.LauncherSyncResponse{},
		schema{"in": "header", "name": wire.LauncherSyncResponseFormatHeader, "schema": schema{"type": "string", "enum": []string{wire.LauncherSyncActivationCompactV1}}, "description": "Optional response format for matched Cloud work-node activations. Exactly one header value of activation-v1 lets the controller return those live decisions in activated_v1 without full run documents; absent, unknown, repeated, or ambiguous values return legacy awards."})
	snapshot := operation("Read awarded execution state or export completed local history as the verified local peer", nil, runstate.LocalPublication{},
		schema{"in": "header", "name": "If-None-Match", "schema": schema{"type": "string"}, "description": "An owner's weak snapshot ETag. The controller answers 304 Not Modified while the snapshot still has that version."},
		schema{"in": "header", "name": localhostwire.SnapshotWaitHeader, "schema": schema{"type": "integer", "minimum": 1}, "description": "Milliseconds, at most 25000, that a conditional owner read may wait at the controller for the snapshot's version to change before it answers 304."},
		schema{"in": "header", "name": localhostwire.SpecHeldHeader, "schema": schema{"type": "string"}, "description": "Hash of the sealed spec the owner already holds. When it is the run's spec, the answer sends the run's spec as null and names the hash in " + localhostwire.SpecOmittedHeader + "."},
		schema{"in": "header", "name": localhostwire.RowsHeldHeader, "schema": schema{"type": "string"}, "description": "Use 1 to request a full baseline, or send the applied snapshot version without quotes and use its weak ETag in If-None-Match to request changed job rows."})
	snapshot.variants = []reflect.Type{reflect.TypeFor[runstate.LocalPublication](), reflect.TypeFor[runstate.RunSnapshot](), reflect.TypeFor[localhostwire.OwnerSnapshotDelta]()}
	etag := schema{"ETag": schema{"description": "Weak version of what an owner acts on in the snapshot; fields such as the store clock change without changing it.", "schema": schema{"type": "string"}}}
	snapshot.headers = schema{
		"ETag":                          etag["ETag"],
		localhostwire.RowsBaseHeader:    schema{"description": "Present on a delta and names its base version. A delta contains at least one replacement job row. Changes without replacement rows return a full snapshot. Nodes replace rows by job ID and Allowed replaces the eligibility set for ready jobs and the owner's current claims. The unchanged sealed plan is omitted and the other fields describe the current snapshot. The owner keeps the last observed lease expiry on jobs without a replacement row.", "schema": schema{"type": "string"}},
		localhostwire.SpecOmittedHeader: schema{"description": "Hash of the sealed spec left out because the owner named it as held; absent when the answer carries its spec.", "schema": schema{"type": "string"}},
	}
	snapshot.responses = schema{
		"304": schema{"description": "The snapshot still has the If-None-Match version, at once or when the wait ends. It has no body.", "headers": etag},
		"503": schema{"description": "The controller stopped while holding the read; read again.", "content": jsonContent(schema{"$ref": "#/components/schemas/internal.apierr.Envelope"})},
	}
	result["GET /api/v1/runs/{run}/local-host/snapshot"] = snapshot
	nodeSnapshot := operation("Read awarded job state and declared artifact and recovery selectors", nil, localhostwire.LocalNodeSnapshot{},
		schema{"in": "header", "name": localhostwire.AcceptedHeldHeader, "schema": schema{"type": "string"}, "description": "Accepted request, spec and plan seals plus acceptance generation the node host already holds from direct node claim or claim-exchange seeding (" + localhostwire.AcceptedGenerationHeader + "). When they match an eligible run's stored acceptance, the answer leaves Run.Spec and Run.Plan null and echoes the exact identity in " + localhostwire.AcceptedOmittedHeader + "."})
	nodeSnapshot.headers = schema{
		localhostwire.AcceptedOmittedHeader: schema{"description": "Accepted identity left out of Run.Spec and Run.Plan because the node host named it as held; absent when the answer carries full documents.", "schema": schema{"type": "string"}},
	}
	result["GET /api/v1/runs/{run}/local-host/nodes/{job}/snapshot"] = nodeSnapshot

	exchangeOp := result["POST /api/v1/claims/exchange"]
	exchangeOp.headers = schema{
		localhostwire.AcceptedGenerationHeader: schema{"description": "Positive plan acceptance generation for an eligible direct node award, seeding " + localhostwire.AcceptedHeldHeader + " on subsequent node snapshot reads.", "schema": schema{"type": "integer", "minimum": 1}},
	}
	result["POST /api/v1/claims/exchange"] = exchangeOp
	result["GET /api/v1/runs/{run}/local-host/nodes/{job}/replay-membership"] = operation("Read the accepted member job IDs a generated job's replay must reconstruct", nil, runstate.ReplayMembership{})

	result["POST /api/v1/team/billing/standing-request"] = operation("Contact operators for High standing, higher limits or larger payments", wire.StandingRequestWrite{}, wire.StandingRequest{})
	result["GET /api/v1/operator/standing-requests"] = operation("List open standing requests", nil, wire.OperatorStandingQueue{})
	result["POST /api/v1/operator/teams/{team}/standing-request/decline"] = operation("Decline a team's open standing request", wire.StandingDecline{}, wire.StandingRequest{})
	result["GET /api/v1/runs/{run}/jobs/{job}/artifacts"] = operation("List committed job artifacts or sign an exact path download", nil, wire.ArtifactPage{}, query("path", "string"))
	result["GET /api/v1/runs/{run}/jobs/{job}/output"] = operation("Read an authorized committed job output", nil, wire.JobOutput{})
	result["GET /api/v1/runs/{run}/children/{child}/jobs/{job}/output"] = operation("Read an authorized child output", nil, wire.JobOutput{})

	for _, path := range []string{"/api/v1/runners/claim", "/api/v1/launcher/claim", "/api/v1/runs/{run}/claim", "/api/v1/runs/{run}/jobs/{job}/claim"} {
		op := operation("Claim work without automatic replay", wire.ClaimRequest{}, wire.ClaimResponse{})
		if path == "/api/v1/runners/claim" || path == "/api/v1/runs/{run}/jobs/{job}/claim" {
			op.headers = schema{
				localhostwire.AcceptedGenerationHeader: schema{"description": "Positive plan acceptance generation for an eligible direct node award, seeding " + localhostwire.AcceptedHeldHeader + " on subsequent node snapshot reads.", "schema": schema{"type": "integer", "minimum": 1}},
			}
		}
		result["POST "+path] = op
	}
	for _, action := range []string{"start", "finish", "skip"} {
		result["POST /api/v1/runs/{run}/jobs/{job}/steps/"+action] = operation("Persist an attempt-fenced step report", wire.StepReportRequest{}, wire.StepRecorded{})
	}
	for _, path := range []string{"/api/v1/tokens", "/api/v1/operator/tokens"} {
		result["GET "+path] = operation("List credential metadata", nil, struct {
			Tokens []capability.Metadata `json:"tokens"`
		}{}, query("kind", "string"), query("include_revoked", "string"))
		var create any = wire.CreateTokenRequest{}
		if path == "/api/v1/operator/tokens" {
			create = wire.CreateServiceTokenRequest{}
		}
		result["POST "+path] = operation("Issue a credential once", create, wire.CreatedToken{})
		result["GET "+path+"/{token}"] = operation("Read credential metadata", nil, capability.Metadata{})
		result["DELETE "+path+"/{token}"] = operation("Revoke a credential", nil, nil)
		result["POST "+path+"/{token}/rotate"] = operation("Rotate a credential once", struct {
			GraceSecs int64      `json:"grace_secs"`
			ExpiresAt *time.Time `json:"expires_at,omitempty"`
		}{}, wire.RotatedToken{})
	}
	result["POST /api/v1/runners"] = operation("Enroll a runner once", wire.EnrollRunnerRequest{}, wire.CreatedToken{})
	result["POST /api/v1/auth/device"] = operation("Start a device sign-in and return its codes once", wire.StartDeviceLoginRequest{}, wire.DeviceLoginStarted{})
	result["POST /api/v1/auth/device/step-up"] = operation("Start an owner's one-hour administration request from a signed-in terminal", wire.StartDeviceLoginRequest{}, wire.DeviceLoginStarted{})
	result["POST /api/v1/auth/device/token"] = operation("Poll a device sign-in; an approval returns its credential once", wire.DeviceCodeRequest{}, wire.DeviceLoginPoll{})
	result["POST /api/v1/auth/device/cancel"] = operation("Withdraw a device sign-in", wire.DeviceCodeRequest{}, nil)
	result["POST /api/v1/auth/device/lookup"] = operation("Show what a pending device sign-in would grant", wire.UserCodeRequest{}, wire.DeviceLoginLookup{})
	result["POST /api/v1/auth/device/approve"] = operation("Approve a device sign-in under this session", wire.UserCodeRequest{}, nil)
	result["POST /api/v1/auth/device/deny"] = operation("Deny a device sign-in", wire.UserCodeRequest{}, nil)
	result["POST /api/v1/team/invitations"] = operation("Invite an address to the team and email the invitation when the daily limits allow", wire.InvitationCreate{}, wire.InvitationCreated{})
	result["GET /api/v1/team/settings"] = operation("Read team enrollment, claim ranking and child-run settings", nil, wire.TeamSettings{})
	result["PUT /api/v1/team/settings"] = operation("Change and audit team enrollment, claim ranking and child-run settings", wire.TeamSettingsUpdate{}, wire.TeamSettings{})
	result["GET /api/v1/data/records"] = operation("Look up an authorized record", nil, wire.DataRecordLookupResult{}, query("kind", "string"), query("name", "string"), query("ref", "string"), query("pipeline", "string"), query("job", "string"), query("key", "string"), query("deadline", "string"), query("verified_default_only", "boolean"))
	result["POST /api/v1/data/records"] = operation("Commit a record", wire.DataRecordWriteRequest{}, wire.DataRecord{})
	for _, path := range []string{"/api/v1/data/upload", "/api/v1/data/commit", "/api/v1/data/records"} {
		op, ok := result["POST "+path]
		if !ok {
			op = operation("Commit a logical record", wire.DataRecordWriteRequest{}, wire.DataRecord{})
		}
		op.parameters = append(op.parameters, query("job", "string"), query("attempt", "integer"), query("generation", "integer"))
		result["POST "+path] = op
	}
	result["POST /api/v1/data/depcache/lookup"] = operation("Look up an authorized dependency cache", wire.DataDepcacheLookupRequest{}, wire.DataDepcacheLookupResult{})
	result["POST /api/v1/data/memo/lookup"] = operation("Look up authorized memo references", wire.DataMemoLookupRequest{}, wire.DataMemoLookupResult{})
	result["POST /api/v1/data/memo/copy"] = operation("Copy memo references to the authenticated attempt", wire.DataMemoLookupRequest{}, wire.DataMemoLookupResult{})
	addCollectionOperations(result)
	addReadParameters(result)
	artifacts := result["GET /api/v1/runs/{run}/jobs/{job}/artifacts"]
	artifacts.variants = []reflect.Type{reflect.TypeFor[wire.ArtifactPage](), reflect.TypeFor[wire.JobArtifacts]()}
	result["GET /api/v1/runs/{run}/jobs/{job}/artifacts"] = artifacts
	return result
}

func addReadParameters(operations map[string]wireOperation) {
	for _, key := range []string{"GET /api/v1/runs", "GET /api/v1/runs/grep"} {
		op := operations[key]
		for _, name := range []string{"parent_run_id", "cursor", "pipeline", "status", "sha", "error", "search"} {
			op.parameters = append(op.parameters, query(name, "string"))
		}
		for _, name := range []string{"started_after", "started_before", "finished_after", "finished_before"} {
			op.parameters = append(op.parameters, schema{"in": "query", "name": name, "schema": schema{"type": "string", "format": "date-time"}})
		}
		for _, name := range []string{"branch", "repo"} {
			op.parameters = append(op.parameters, schema{"in": "query", "name": name, "style": "form", "explode": true, "schema": schema{"type": "array", "items": schema{"type": "string"}}})
		}
		op.parameters = append(op.parameters, schema{"in": "query", "name": "limit", "schema": schema{"type": "integer", "minimum": 1}}, query("after_number", "integer"), query("root_only", "boolean"))
		if key == "GET /api/v1/runs/grep" {
			op.parameters = append(op.parameters, query("grep", "string"), query("job", "string"), query("max_matches", "integer"))
		} else {
			op.variants = []reflect.Type{reflect.TypeFor[wire.RunPage](), reflect.TypeFor[wire.RunSummaryPage]()}
			op.parameters = append(op.parameters, schema{"in": "query", "name": "view", "description": "Select summary for listing fields only. The controller reads each run's listing inputs and current state. Execution documents, notices and trust class are omitted. Error and search filters require full details and return HTTP 400 with this view.", "schema": schema{"type": "string", "enum": []string{wire.RunViewSummary}}})
		}
		operations[key] = op
	}
	latest := operations["GET /api/v1/pipelines/{name}/latest"]
	latest.parameters = append(latest.parameters, schema{"in": "query", "name": "repo", "style": "form", "explode": true, "description": "Exact repository display names that further restrict authorized candidates.", "schema": schema{"type": "array", "items": schema{"type": "string"}}})
	operations["GET /api/v1/pipelines/{name}/latest"] = latest

	for _, key := range []string{"GET /api/v1/runs/{run}/logs", "GET /api/v1/runs/{run}/jobs/{job}/logs", "GET /api/v1/runs/{run}/logs/search"} {
		op := operations[key]
		if key != "GET /api/v1/runs/{run}/jobs/{job}/logs" {
			op.parameters = append(op.parameters, query("job", "string"))
		}
		for _, name := range []string{"cursor", "lines", "grep", "since"} {
			op.parameters = append(op.parameters, query(name, "string"))
		}
		for _, name := range []string{"tail", "head"} {
			op.parameters = append(op.parameters, query(name, "integer"))
		}
		for _, name := range []string{"tree", "events_only", "no_events"} {
			op.parameters = append(op.parameters, query(name, "boolean"))
		}
		operations[key] = op
	}
}

func addCollectionOperations(operations map[string]wireOperation) {
	for path, field := range map[string]string{
		"/api/v1/secrets":              "secrets",
		"/api/v1/tokens":               "tokens",
		"/api/v1/operator/tokens":      "tokens",
		"/api/v1/team/git-credentials": "credentials",
		"/api/v1/team/members":         "members",
		"/api/v1/team/invitations":     "invitations",
		"/api/v1/team/github-app":      "installations",
		"/api/v1/team/github-app/installations/{installation}/repositories": "repositories",
		"/api/v1/team/github-app/triggers":                                  "triggers",
		"/api/v1/team/github-app/extra-repos":                               "extra_repos",
		"/api/v1/team/github-app/deliveries/failed":                         "deliveries",
		"/api/v1/team/github-app/automation":                                "automation",
		"/api/v1/runners/github":                                            "bindings",
		"/api/v1/runners":                                                   "runners",
		"/api/v1/pools":                                                     "pools",
		"/api/v1/sizing":                                                    "sizing",
		"/api/v1/subscriptions":                                             "subscriptions",
		"/api/v1/operator/teams":                                            "teams",
		"/api/v1/me/identities":                                             "identities",
		"/api/v1/me/team-deletions":                                         "deletions",
		"/api/v1/approvals":                                                 "approvals",
		"/api/v1/runs/{run}/approvals":                                      "approvals",
		"/api/v1/runs/{run}/attempts":                                       "runs",
		"/api/v1/runs/{run}/jobs":                                           "jobs",
		"/api/v1/runs/{run}/jobs/{job}/attempts":                            "attempts",
		"/api/v1/runs/{run}/jobs/{job}/artifacts":                           "artifacts",
		"/api/v1/runs/{run}/jobs/{job}/steps":                               "steps",
		"/api/v1/runs/{run}/steps":                                          "steps",
		"/api/v1/runs/{run}/debug-pauses":                                   "pauses",
		"/api/v1/schedules":                                                 "schedules",
	} {
		key := "GET " + path
		op, exists := operations[key]
		if !exists {
			op.summary = "List " + field
		}
		op.collection = field
		op.parameters = append(op.parameters,
			schema{"in": "query", "name": "limit", "schema": schema{"type": "integer", "minimum": 1, "maximum": 200, "default": 50}},
			schema{"in": "query", "name": "cursor", "description": "Use next_cursor from the previous page with the same team and filters.", "schema": schema{"type": "string"}},
		)
		operations[key] = op
	}
}
