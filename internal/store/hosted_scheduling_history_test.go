package store_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type hostedHistoryJob struct {
	ID, Status, Outcome, Expansion string
	Sequence, Attempt, Generation  int64
	Ready, Claimed, Cancelled      bool
}

type hostedHistoryStep struct {
	Action, Run, Reason string
	Cancelled, Finished bool
	Jobs                []hostedHistoryJob
}

func TestHostedSchedulingHistoryParity(t *testing.T) {
	t.Setenv("SPARKWING_COMPACT_EXCHANGE", "1")
	for _, seed := range []uint64{2, 3, 9} {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			var reference []hostedHistoryStep
			var postgresFullReads int
			for _, dialect := range []string{"sqlite", "controller"} {
				for _, full := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s/full=%t", dialect, full), func(t *testing.T) {
						if dialect == "controller" {
							storetest.PostgresURL(t)
						}
						if full {
							t.Setenv("SPARKWING_BOUNDED_SCHEDULING", "")
						} else {
							t.Setenv("SPARKWING_BOUNDED_SCHEDULING", "1")
						}
						got, fullReads := replayHostedSchedulingHistory(t, dialect, seed)
						if dialect == "controller" {
							if full {
								postgresFullReads = fullReads
							} else if fullReads >= postgresFullReads {
								t.Fatalf("bounded path used %d whole-graph reads, full path used %d", fullReads, postgresFullReads)
							}
						}
						if reference == nil {
							reference = got
							return
						}
						if len(got) != len(reference) {
							t.Fatalf("recorded %d steps, expected %d", len(got), len(reference))
						}
						for i, step := range got {
							if !reflect.DeepEqual(step, reference[i]) {
								t.Fatalf("step %d (%s) differs\n got: %+v\nwant: %+v", i, step.Action, step, reference[i])
							}
						}
					})
				}
			}
		})
	}
}

func replayHostedSchedulingHistory(t *testing.T, dialect string, seed uint64) ([]hostedHistoryStep, int) {
	t.Helper()
	ctx := t.Context()
	fullReads := 0
	trace := &store.StatementTrace{BeforeStatement: func(query string) {
		if strings.Contains(query, "COALESCE(claim_spec_json,spec_json),plan_json,lineage_json FROM runs") {
			fullReads++
		}
	}}
	st := tracedPlanStore(t, dialect, trace)
	trace.Enabled.Store(true)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	st.SetTestClock(t, func() time.Time { return now })
	random := rand.New(rand.NewPCG(seed, 509))
	parents := []string{"left", "middle", "right"}
	random.Shuffle(len(parents), func(i, j int) { parents[i], parents[j] = parents[j], parents[i] })
	expansionFirst := seed%2 == 0
	operator, err := acceptanceBootstrap(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	authority := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: operator.Capability.Prefix}
	launcher, err := st.AsOperator().ProvisionCapability(ctx, capability.ProvisionSpec{
		Kind: capability.ProvisionService, Authority: &authority, RegistrationID: "service:history-launcher",
		Subject: capability.Subject{Kind: capability.SubjectService, ID: "history-launcher"}, Binding: capability.Binding{Kind: capability.BindingNone},
		Grants: []capability.Grant{capability.ClaimsLaunch}, Metered: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var history []hostedHistoryStep
	for _, kind := range []string{"dag", "generated", "cancel"} {
		tenant, request, err := storePlanSealRequestFor(ctx, st, "history-"+kind, false, func(in *store.IntakeRequest, plan *nodewire.PlanDoc) {
			in.Request.Dispatch = runspec.DispatchController
			job := func(id string, deps ...string) nodewire.JobSpec {
				return nodewire.JobSpec{ID: id, Needs: deps, Steps: []nodewire.StepSpec{{ID: "body"}}}
			}
			switch kind {
			case "dag":
				retry := job("retry", "join")
				retry.Retry = &nodewire.RetrySpec{Attempts: 2}
				skipped := job("skipped", "retry")
				skipped.OnFailureOf = "retry"
				a, b := job("group-a"), job("group-b")
				a.Concurrency, b.Concurrency = []nodewire.ConcurrencySpec{admissionGroup(1, 1)}, []nodewire.ConcurrencySpec{admissionGroup(1, 1)}
				plan.Jobs = []nodewire.JobSpec{job("root"), job("left", "root"), job("middle", "root"), job("right", "root"), job("join", parents...), retry, job("failure", "retry"), job("dependent", "failure"), skipped, a, b}
			case "generated":
				generator := job("generator")
				generator.Closures.Generate = []string{"children"}
				plan.Jobs = []nodewire.JobSpec{generator, job("sibling")}
			case "cancel":
				plan.Jobs = []nodewire.JobSpec{job("running"), job("unreleased", "running")}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		run := runspec.RunID(request.RunID)
		record := func(action string) {
			t.Helper()
			snapshot, err := tenant.ReadSnapshot(ctx, request.RunID)
			if err != nil {
				t.Fatal(err)
			}
			state := hostedHistoryStep{Action: kind + "/" + action, Run: string(snapshot.Run.State), Reason: snapshot.Run.CancelReason, Cancelled: snapshot.Run.CancelRequestedAt != nil, Finished: snapshot.Run.FinishedAt != nil}
			for _, row := range snapshot.Nodes {
				state.Jobs = append(state.Jobs, hostedHistoryJob{
					ID: string(row.Ref.NodeID), Status: string(row.Status), Outcome: string(row.Outcome), Expansion: string(row.Expansion),
					Sequence: row.StateSeq, Attempt: int64(row.Attempt), Generation: int64(row.Generation),
					Ready: row.ReadyAt != nil, Claimed: row.ClaimedBy != "", Cancelled: row.CancelRequestedAt != nil,
				})
			}
			slices.SortFunc(state.Jobs, func(a, b hostedHistoryJob) int { return cmp.Compare(a.ID, b.ID) })
			history = append(history, state)
			now = now.Add(time.Second)
		}
		if _, err := tenant.AcceptPlan(ctx, request); err != nil {
			t.Fatal(err)
		}
		record("accept")
		ref := func(id string) runspec.NodeRef { return runspec.NodeRef{RunID: run, NodeID: runspec.NodeID(id)} }
		demand := func(id string) store.UnitDemand {
			return store.UnitDemand{CapabilityPrefix: launcher.Capability.Prefix, Target: &store.UnitRef{Kind: capability.UnitNode, RunID: run, NodeID: runspec.NodeID(id)}}
		}
		start := func(id string) runstate.Actor {
			t.Helper()
			award, err := st.AsOperator().ClaimUnit(ctx, demand(id))
			if err != nil {
				t.Fatalf("claim %s: %v", id, err)
			}
			record("award-" + id)
			token, err := st.AsOperator().ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: award.Award.CapabilityPrefix})
			if err != nil {
				t.Fatal(err)
			}
			prefix := token.Capability.Prefix
			actor := runstate.Actor{
				Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, CapabilityPrefix: prefix,
				NodeFence: runspec.NodeFence{RunID: run, NodeID: ref(id).NodeID, Holder: award.Award.Holder, Generation: award.Award.Generation},
			}
			binding := runstate.CapacityBinding{RunID: request.RunID, NodeID: id, Generation: int64(actor.Generation)}
			if got, err := tenant.MayStart(ctx, binding, actor); err != nil || got.Kind != runstate.AcquireGranted {
				t.Fatalf("start capacity %s: %+v, %v", id, got, err)
			}
			if _, err := tenant.TransitionNode(ctx, store.StartNode{Ref: ref(id), Actor: actor, SourceAttempt: new(runspec.AttemptOrdinal(0))}); err != nil {
				t.Fatalf("start %s: %v", id, err)
			}
			record("start-" + id)
			return actor
		}
		report := func(id string, actor runstate.Actor, attempt runspec.AttemptOrdinal, outcome runstate.NodeState) {
			t.Helper()
			if _, err := tenant.TransitionNode(ctx, store.ReportNode{Ref: ref(id), Actor: actor, SourceAttempt: &attempt, Outcome: outcome, Result: &runstate.NodeResult{Outcome: outcome}}); err != nil {
				t.Fatalf("report %s: %v", id, err)
			}
			record("report-" + id)
		}
		switch kind {
		case "dag":
			report("root", start("root"), 1, runstate.NodeSuccess)
			running := map[string]runstate.Actor{}
			for _, id := range []string{"left", "middle", "right"} {
				running[id] = start(id)
			}
			for i, id := range parents {
				report(id, running[id], 1, runstate.NodeSuccess)
				join, err := tenant.ReadNode(ctx, ref("join"))
				if err != nil || (join.ReadyAt != nil) != (i == len(parents)-1) {
					t.Fatalf("join readiness after parent %s: ready=%t, %v", id, join.ReadyAt != nil, err)
				}
			}
			report("join", start("join"), 1, runstate.NodeSuccess)
			retry := start("retry")
			if _, err := tenant.TransitionNode(ctx, store.RetryNode{Ref: ref("retry"), Actor: retry, SourceAttempt: new(runspec.AttemptOrdinal(1)), Result: &runstate.NodeResult{Outcome: runstate.NodeFailed}}); err != nil {
				t.Fatal(err)
			}
			record("retry")
			report("retry", retry, 2, runstate.NodeSuccess)
			report("failure", start("failure"), 1, runstate.NodeFailed)
			skipped, err := tenant.ReadNode(ctx, ref("skipped"))
			if err != nil || skipped.Outcome != runstate.NodeSkipped {
				t.Fatalf("failure handler outcome = %s, %v", skipped.Outcome, err)
			}
			dependent, err := tenant.ReadNode(ctx, ref("dependent"))
			if err != nil || dependent.Outcome != runstate.NodeCancelled {
				t.Fatalf("failed job's dependent outcome = %s, %v", dependent.Outcome, err)
			}
			group := []string{"group-a", "group-b"}
			random.Shuffle(len(group), func(i, j int) { group[i], group[j] = group[j], group[i] })
			holder := start(group[0])
			_, blocked := st.AsOperator().ClaimUnit(ctx, demand(group[1]))
			if !errors.Is(blocked, store.ErrClaimCapacityUnavailableForTest) {
				t.Fatalf("occupied concurrency group: %v", blocked)
			}
			record("blocked-concurrency")
			report(group[0], holder, 1, runstate.NodeSuccess)
			report(group[1], start(group[1]), 1, runstate.NodeSuccess)
		case "generated":
			sibling := start("sibling")
			report("generator", start("generator"), 1, runstate.NodeSuccess)
			expand := func() {
				t.Helper()
				award, err := st.AsOperator().ClaimUnit(ctx, store.UnitDemand{
					CapabilityPrefix: launcher.Capability.Prefix,
					Target:           &store.UnitRef{Kind: capability.UnitEval, RunID: run, NodeID: "generator", SourceGeneration: 1},
				})
				if err != nil {
					t.Fatal(err)
				}
				token, err := st.AsOperator().ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: award.Award.CapabilityPrefix})
				if err != nil {
					t.Fatal(err)
				}
				prefix := token.Capability.Prefix
				_, err = tenant.AcceptExpansion(ctx, store.ExpansionSubmission{
					Source: ref("generator"), SourceGeneration: 1,
					Actor:        runstate.Actor{Kind: runstate.ActorRunHost, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, CapabilityPrefix: prefix, Owner: award.Owner},
					Registration: runspec.SecretRegistration{Version: 1}, Body: json.RawMessage(`{"jobs":[{"id":"child","steps":[{"id":"body"}],"groups":["children"],"deps":["generator"]}]}`),
				})
				if err != nil {
					t.Fatal(err)
				}
				record("expand")
			}
			if expansionFirst {
				expand()
				report("sibling", sibling, 1, runstate.NodeSuccess)
			} else {
				report("sibling", sibling, 1, runstate.NodeSuccess)
				expand()
			}
			report("child", start("child"), 1, runstate.NodeSuccess)
		case "cancel":
			running := start("running")
			actor := runstate.Actor{Kind: runstate.ActorOperator, Authority: request.Seal.Request.AuthorityRef}
			if _, err := tenant.TransitionRun(ctx, runstate.RunTransition{RunID: run, Actor: actor, To: runstate.RunCancelled, Cause: runstate.RunCancel, Reason: "history"}); err != nil {
				t.Fatal(err)
			}
			record("cancel")
			report("running", running, 1, runstate.NodeCancelled)
		}
		if end := history[len(history)-1]; !end.Finished || (kind == "dag" && end.Run != string(runstate.RunFailed)) ||
			(kind == "generated" && end.Run != string(runstate.RunSuccess)) || (kind == "cancel" && end.Run != string(runstate.RunCancelled)) {
			t.Fatalf("unexpected final outcome for %s: %+v", kind, end)
		}
	}
	return history, fullReads
}
