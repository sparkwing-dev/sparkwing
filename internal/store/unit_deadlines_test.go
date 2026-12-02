package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestReaperQueueDeadlineKeepsLiveClaimsAndFreshReleases(t *testing.T) {
	s, demand := unitClaimFixture(t)
	now := s.now()
	s.clock = func() time.Time { return now }
	claim, err := s.AsOperator().ClaimUnit(t.Context(), demand)
	if err != nil {
		t.Fatal(err)
	}
	demand.Target = &UnitRef{Kind: capability.UnitTrigger, RunID: runspec.RunID(claim.RunID)}
	if _, err := s.AsOperator().ClaimUnit(t.Context(), demand); err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(runspec.SealedRequest{Request: runspec.Request{Options: runspec.Options{ClaimWait: runspec.Setting[time.Duration]{Optional: runspec.Optional[time.Duration]{Set: true, Value: time.Minute}}}}})
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, s.db, `UPDATE runs SET request_json=?,claim_wait_ns=?`, request, int64(time.Minute))
	rewriteSchemaExec(t, s.db, `UPDATE nodes SET queue_started_at=? WHERE node_id='job'`, now.Add(-time.Hour).UnixNano())
	for _, id := range []string{"old", "fresh"} {
		started := now
		if id == "old" {
			started = now.Add(-time.Minute)
		}
		rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,ready_at,queue_started_at) VALUES ('a','run',?,'pending',?,?,?,?)`, id, []byte(`{"id":"`+id+`"}`), []byte(`{}`), started.UnixNano(), started.UnixNano())
	}
	reaped, err := s.AsOperator().ReapUnits(t.Context(), 10)
	if err != nil || len(reaped) != 1 || reaped[0].NodeID != "old" || !reaped[0].Failed {
		t.Fatalf("queue expiry: %+v, %v", reaped, err)
	}
	tenant := &Tenant{s: s, team: claim.Team}
	old, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "old"})
	if err != nil || old.Outcome != runstate.NodeFailed || old.ReadyAt != nil {
		t.Fatalf("expired row: %+v, %v", old, err)
	}
	var reason string
	if err := s.db.QueryRow(`SELECT failure_reason FROM nodes WHERE team='a' AND run_id='run' AND node_id='old'`).Scan(&reason); err != nil || reason != "queue_timeout" {
		t.Fatalf("failure reason: %s, %v", reason, err)
	}
	fresh, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "fresh"})
	if err != nil || fresh.ReadyAt == nil || fresh.Status != runstate.StatusPending {
		t.Fatalf("fresh release: %+v, %v", fresh, err)
	}
	actor := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: claim.Award.CapabilityPrefix}, CapabilityPrefix: claim.Award.CapabilityPrefix, NodeFence: runspec.NodeFence{RunID: runspec.RunID(claim.RunID), NodeID: runspec.NodeID(claim.NodeID), Holder: claim.Award.Holder, Generation: claim.Award.Generation}}
	if _, err := tenant.RenewNodeClaim(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "job"}, actor); err != nil {
		t.Fatalf("live claim expired by queue wait: %v", err)
	}
}

func TestReaperSettlesQueuedJobBeforeRunFinishes(t *testing.T) {
	tenant, request, now := planFixture(t, runspec.DispatchController)
	request.Seal.Plan = []byte(`{"claim_wait_ms":60000,"jobs":[{"id":"job","steps":[{"id":"step"}]}]}`)
	var plan nodewire.PlanDoc
	if err := json.Unmarshal(request.Seal.Plan, &plan); err != nil {
		t.Fatal(err)
	}
	request.Seal.Resolved.Settings, _ = settings.ResolvePlan(settings.PlanInputs{Request: request.Seal.Request, Declarations: request.Seal.Declarations, Plan: plan})
	if _, err := tenant.AcceptPlan(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(request.RunID), NodeID: "job"}
	job, err := tenant.ReadNode(t.Context(), ref)
	if err != nil || job.Status != runstate.StatusPending || job.ClaimedBy != "" || job.QueueStartedAt == nil {
		t.Fatalf("job was not queued without a claim: %+v, %v", job, err)
	}
	finish := runstate.RunTransition{RunID: ref.RunID, Actor: controllerActor(request.RunID), Cause: runstate.RunFinish}
	if _, err := tenant.TransitionRun(t.Context(), finish); err == nil || !strings.Contains(err.Error(), "run has unsettled jobs") {
		t.Fatalf("finish with a queued job: %v", err)
	}
	run, err := tenant.ReadRun(t.Context(), request.RunID)
	if err != nil || run.FinishedAt != nil {
		t.Fatalf("run finished with a queued job: %+v, %v", run, err)
	}

	*now = now.Add(time.Minute)
	reaped, err := tenant.s.AsOperator().ReapUnits(t.Context(), 10)
	if err != nil || len(reaped) != 1 || !reaped[0].Failed {
		t.Fatalf("accepted claim wait: %+v, %v", reaped, err)
	}
	run, err = tenant.ReadRun(t.Context(), request.RunID)
	if err != nil || run.State != runstate.RunFailed || run.FinishedAt == nil {
		t.Fatalf("expired plan state: %s, %v", run.State, err)
	}
	job, err = tenant.ReadNode(t.Context(), ref)
	if err != nil || job.Status != runstate.StatusDone {
		t.Fatalf("finished run retained a queued job: %+v, %v", job, err)
	}
}

func TestReaperExpiresUnclaimedOwnerAndJobQueues(t *testing.T) {
	for _, kind := range []string{"owner", "job"} {
		t.Run(kind, func(t *testing.T) {
			tenant, now := ownerReaperFixture(t, false, 0, runspec.OriginTrigger)
			request := runspec.SealedRequest{AdmittedAt: now.Add(-time.Minute), Request: runspec.Request{Options: runspec.Options{ClaimWait: runspec.Setting[time.Duration]{Optional: runspec.Optional[time.Duration]{Set: true, Value: time.Minute}}}}}
			raw, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET request_json=?,claim_wait_ns=?,created_at=?,status='pending' WHERE id='run'`, raw, int64(time.Minute), now.Add(-time.Minute).UnixNano())
			rewriteSchemaExec(t, tenant.s.db, `UPDATE triggers SET status='pending',claimed_by=NULL,capability_prefix='',lease_expires_at=NULL,claimed_at=NULL,started_at=NULL WHERE id='run'`)
			if kind == "job" {
				seedTriggerClaim(t, tenant.s, "run", "live", "live", 1, now.Add(time.Hour))
				rewriteSchemaExec(t, tenant.s.db, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,ready_at,queue_started_at) VALUES ('a','run','queued','pending',?, ?,?,?)`, []byte(`{"id":"queued"}`), []byte(`{}`), now.Add(-time.Minute).UnixNano(), now.Add(-time.Minute).UnixNano())
			}
			*now = now.Add(-time.Nanosecond)
			if reaped, err := tenant.s.AsOperator().ReapUnits(t.Context(), 10); err != nil || len(reaped) != 0 {
				t.Fatalf("early expiry = %+v, %v", reaped, err)
			}
			*now = now.Add(time.Nanosecond)
			reaped, err := tenant.s.AsOperator().ReapUnits(t.Context(), 10)
			if err != nil || len(reaped) != 1 || !reaped[0].Failed || reaped[0].Disruptions != 0 {
				t.Fatalf("queue expiry = %+v, %v", reaped, err)
			}
		})
	}
}

func TestReaperApprovalDeadlineAndCancellation(t *testing.T) {
	for _, policy := range []string{"approve", "deny", "cancel", "indefinite"} {
		t.Run(policy, func(t *testing.T) {
			tenant, now := ownerReaperFixture(t, false, 0, runspec.OriginTrigger)
			rewriteSchemaExec(t, tenant.s.db, `UPDATE triggers SET lease_expires_at=? WHERE id='run'`, now.Add(time.Hour).UnixNano())
			rewriteSchemaExec(t, tenant.s.db, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json) VALUES ('a','run','approval','approval_pending',?,?)`, []byte(`{"id":"approval","approval":{}}`), []byte(`{}`))
			timeout := time.Minute.Milliseconds()
			storedPolicy := policy
			if policy == "indefinite" {
				timeout, storedPolicy = 0, "deny"
			}
			if policy == "cancel" {
				storedPolicy = "approve"
				rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET cancel_requested_at=? WHERE id='run'`, now.UnixNano())
			}
			rewriteSchemaExec(t, tenant.s.db, `INSERT INTO approvals(team,run_id,node_id,requested_at,timeout_ms,on_timeout) VALUES ('a','run','approval',?,?,?)`, now.Add(-time.Minute).UnixNano(), timeout, storedPolicy)
			reaped, err := tenant.s.AsOperator().ReapUnits(t.Context(), 10)
			if err != nil {
				t.Fatal(err)
			}
			node, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "approval"})
			if err != nil {
				t.Fatal(err)
			}
			want := runstate.NodeFailed
			if policy == "approve" {
				want = runstate.NodeSuccess
			}
			if policy == "cancel" {
				want = runstate.NodeCancelled
			}
			if policy == "indefinite" {
				if len(reaped) != 0 || node.Status != runstate.StatusApprovalPending {
					t.Fatal("indefinite approval expired")
				}
			} else if len(reaped) != 1 || node.Outcome != want {
				t.Fatalf("approval = %+v, outcome = %s", reaped, node.Outcome)
			}
		})
	}
}

func TestReaperRetryQueueStartsAtNewRunCreation(t *testing.T) {
	tenant, now := ownerReaperFixture(t, false, 0, runspec.OriginTrigger)
	request := runspec.SealedRequest{AdmittedAt: now.Add(-24 * time.Hour), Request: runspec.Request{Options: runspec.Options{ClaimWait: runspec.Setting[time.Duration]{Optional: runspec.Optional[time.Duration]{Set: true, Value: time.Minute}}}}}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET request_json=?,created_at=?,claim_wait_ns=?,status='pending',lineage_json=? WHERE id='run'`, raw, now.UnixNano(), int64(time.Minute), []byte(`{"retry_of":"earlier"}`))
	rewriteSchemaExec(t, tenant.s.db, `UPDATE triggers SET status='pending',claimed_by=NULL,capability_prefix='',lease_expires_at=NULL,claimed_at=NULL,started_at=NULL WHERE id='run'`)
	actor := runstate.Actor{Kind: runstate.ActorReaper, Owner: runstate.OwnerLeaseRef{Kind: runstate.OwnerController}}
	if _, err := tenant.TransitionRun(t.Context(), runstate.RunTransition{RunID: "run", To: runstate.RunFailed, Cause: runstate.RunQueueTimeout, Actor: actor}); err == nil {
		t.Fatal("old seal expired the new queue")
	}
	if got, err := tenant.s.AsOperator().ReapUnits(t.Context(), 10); err != nil || len(got) != 0 {
		t.Fatalf("early reaping: %+v, %v", got, err)
	}
	*now = now.Add(time.Minute)
	got, err := tenant.s.AsOperator().ReapUnits(t.Context(), 10)
	if err != nil || len(got) != 1 || !got[0].Failed {
		t.Fatalf("queue deadline: %+v, %v", got, err)
	}
}
