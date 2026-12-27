package nodehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestGeneratorReplay(t *testing.T) {
	for _, host := range []string{"run_wide", "job_bound"} {
		t.Run(host, func(t *testing.T) { testGeneratorReplay(t, host == "job_bound") })
	}
}

func testGeneratorReplay(t *testing.T, jobBound bool) {
	t.Helper()
	modes := []string{"accepted_names", "cross_group", "cross_source", "nested", "recovery_ancestry", "duplicate_source", "dropped_peer", "changed_peer", "changed_base", "wrong_group", "unknown_field", "conflicting_source", "conflicting_output", "invalid_output", "undeclared_generator"}
	if jobBound {
		modes = append(modes, "foreign_membership", "missing_member", "membership_other_generation", "membership_other_body", "membership_unsupported")
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			var trace []string
			var processes []*scriptedSDK
			input, persisted, _ := executionHostFixture(t, "success", &trace, &processes)
			input.RouteBinding.Routes.Bearer = ""
			job := input.Accepted.Plan.Jobs[0]
			job.Groups, job.Needs = []string{"target"}, []string{"peer"}
			crossSource := mode == "cross_source" || mode == "recovery_ancestry"
			if mode == "recovery_ancestry" {
				job.OnFailureOf = "peer"
			}
			peer := nodewire.JobSpec{ID: "peer", Groups: []string{"peers"}, Steps: []nodewire.StepSpec{{ID: "body"}}}
			sourceJob := nodewire.JobSpec{ID: "source", Closures: nodewire.ClosureSpec{Generate: []string{"target", "peers", "empty"}}, Steps: []nodewire.StepSpec{{ID: "body"}}}
			if crossSource {
				sourceJob.Closures.Generate = []string{"target", "empty"}
			}
			input.Accepted.Plan = nodewire.PlanDoc{Jobs: []nodewire.JobSpec{sourceJob}}
			if crossSource {
				input.Accepted.Plan.Jobs = append(input.Accepted.Plan.Jobs, nodewire.JobSpec{ID: "other-source", Closures: nodewire.ClosureSpec{Generate: []string{"peers"}}, Steps: []nodewire.StepSpec{{ID: "body"}}})
			}
			if mode == "nested" {
				sourceJob.Groups = []string{"ancestors"}
				input.Accepted.Plan.Jobs = []nodewire.JobSpec{{ID: "root", Closures: nodewire.ClosureSpec{Generate: []string{"ancestors"}}, Steps: []nodewire.StepSpec{{ID: "body"}}}}
			}
			var generatedNames []nodewire.JobSpec
			if mode == "accepted_names" {
				for _, id := range []string{"Build", "BUILD", strings.Repeat("a", 256)} {
					input.Accepted.Plan.Jobs = append(input.Accepted.Plan.Jobs, nodewire.JobSpec{ID: id, Steps: []nodewire.StepSpec{{ID: "body"}}})
				}
				for _, id := range []string{"Shard", "shard", strings.Repeat("b", 256)} {
					generatedNames = append(generatedNames, nodewire.JobSpec{ID: id, Groups: []string{"peers"}, Steps: []nodewire.StepSpec{{ID: "body"}}})
				}
			}
			planHash, _ := runspec.CanonicalHash(input.Accepted.Plan)
			input.Accepted.PlanHash = string(planHash)
			persisted.snapshot.Run.Spec.PlanHash = planHash
			input.Accepted.Spec, _ = json.Marshal(persisted.snapshot.Run.Spec)
			persisted.snapshot.Run.Plan, _ = json.Marshal(input.Accepted.Plan)
			persisted.snapshot.Run.PlanHash = string(planHash)
			jobHash, _ := runspec.CanonicalHash(job)
			input.SpecHash = string(jobHash)
			persisted.snapshot.Nodes[0].SpecHash = input.SpecHash
			persisted.snapshot.Nodes[0].Spec, _ = json.Marshal(job)
			accepted := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{job, peer}}
			if crossSource {
				accepted.Jobs = accepted.Jobs[:1]
			}
			accepted.Jobs = append(accepted.Jobs, generatedNames...)
			body, _ := json.Marshal(accepted)
			bodyHash, _ := runspec.CanonicalHash(accepted)
			persisted.snapshot.Expansions = []runstate.AcceptedExpansionRow{{Source: runspec.NodeRef{RunID: "run", NodeID: "source"}, SourceGeneration: 0, Body: body, BodyHash: string(bodyHash)}}
			peerHash, _ := runspec.CanonicalHash(peer)
			peerBody, _ := json.Marshal(peer)
			s := persisted
			s.nodes = map[string]runstate.NodeRow{"peer": {Ref: runspec.NodeRef{RunID: "run", NodeID: "peer"}, Spec: peerBody, SpecHash: string(peerHash)}}
			for _, generated := range generatedNames {
				raw, _ := json.Marshal(generated)
				hash, _ := runspec.CanonicalHash(generated)
				s.nodes[generated.ID] = runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(generated.ID)}, Spec: raw, SpecHash: string(hash)}
			}
			read := s.readNode
			s.readNode = func(ctx context.Context, ref runspec.NodeRef) (runstate.NodeRow, error) {
				if row, ok := s.nodes[string(ref.NodeID)]; ok && row.Ref == ref {
					return row, nil
				}
				return read(ctx, ref)
			}
			input.Replay = []GeneratorReplay{{SourceJob: "source", SourceGeneration: 0, GeneratorID: "target", Output: json.RawMessage(`{"value":7}`)}}
			if crossSource {
				body := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{peer}}
				raw, _ := json.Marshal(body)
				hash, _ := runspec.CanonicalHash(body)
				persisted.snapshot.Expansions = append(persisted.snapshot.Expansions, runstate.AcceptedExpansionRow{Source: runspec.NodeRef{RunID: "run", NodeID: "other-source"}, SourceGeneration: 2, Body: raw, BodyHash: string(hash)})
				persisted.snapshot.Nodes = append(persisted.snapshot.Nodes, s.nodes["peer"])
				input.Replay = append(input.Replay, GeneratorReplay{SourceJob: "other-source", SourceGeneration: 2, GeneratorID: "peers", Output: json.RawMessage(`{"value":7}`)})
			}
			if mode == "nested" {
				expansion := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{sourceJob}}
				raw, _ := json.Marshal(expansion)
				hash, _ := runspec.CanonicalHash(expansion)
				persisted.snapshot.Expansions = append(persisted.snapshot.Expansions, runstate.AcceptedExpansionRow{Source: runspec.NodeRef{RunID: "run", NodeID: "root"}, SourceGeneration: 2, Body: raw, BodyHash: string(hash)})
				raw, _ = json.Marshal(sourceJob)
				hash, _ = runspec.CanonicalHash(sourceJob)
				s.nodes["source"] = runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "source"}, Spec: raw, SpecHash: string(hash)}
				persisted.snapshot.Nodes = append(persisted.snapshot.Nodes, s.nodes["source"], s.nodes["peer"])
				input.Replay = append([]GeneratorReplay{{SourceJob: "root", SourceGeneration: 2, GeneratorID: "ancestors", Output: json.RawMessage(`{"value":7}`)}}, input.Replay...)
			}
			var recovery *nodewire.JobFailure
			if mode == "recovery_ancestry" {
				row := s.nodes["peer"]
				row.Status, row.Outcome = runstate.StatusDone, runstate.NodeFailed
				s.nodes["peer"] = row
				recovery = &nodewire.JobFailure{Job: "peer", Stage: "action", Error: &apierr.Error{Code: apierr.SDKError, Message: "recorded failure"}}
			}
			if mode == "conflicting_source" {
				input.Replay = append(input.Replay, GeneratorReplay{SourceJob: "source", SourceGeneration: 1, GeneratorID: "peers", Output: json.RawMessage(`{"value":7}`)})
			}
			if mode == "duplicate_source" || mode == "conflicting_output" {
				replay := input.Replay[0]
				replay.GeneratorID = "peers"
				if mode == "conflicting_output" {
					replay.Output = json.RawMessage(`{"value":8}`)
				}
				input.Replay = append(input.Replay, replay)
			}
			if mode == "invalid_output" {
				input.Replay[0].Output = nil
			}
			if mode == "undeclared_generator" {
				input.Replay[0].GeneratorID = "undeclared"
			}
			var calls []string
			served := input.Accepted.Plan
			if mode == "changed_base" {
				served.Jobs = append([]nodewire.JobSpec(nil), served.Jobs...)
				served.Jobs[0].Steps = append(served.Jobs[0].Steps, nodewire.StepSpec{ID: "extra"})
			}
			sdk := newExecutionSDK(served, input, "success", &trace)
			process := replaySDK(sdk, recovery, func(request nodewire.Request) (json.RawMessage, error) {
				calls = append(calls, request.Closure)
				if request.Job != "" || string(request.Input) != `{"value":7}` {
					return nil, errors.New("replay lost recorded source output")
				}
				jobs := []nodewire.JobSpec{}
				switch request.Closure {
				case "ancestors":
					jobs = append(jobs, sourceJob)
				case "target":
					jobs = append(jobs, job)
				case "peers":
					if mode != "dropped_peer" {
						if mode == "changed_peer" {
							peer.Optional = true
						}
						if mode == "wrong_group" {
							peer.Groups = []string{"target"}
						}
						if mode == "unknown_field" {
							return json.RawMessage(`{"jobs":[{"id":"peer","groups":["peers"],"unknown":true}]}`), nil
						}
						jobs = append(append(jobs, peer), generatedNames...)
					}
				case "empty":
				default:
					return nil, errors.New("unexpected generator")
				}
				return json.Marshal(nodewire.PlanDoc{Jobs: jobs})
			})
			var executorStore NodeTransitionStore = s
			if jobBound {
				membership, err := replayMembershipOracle(persisted.snapshot, input.NodeID)
				switch mode {
				case "foreign_membership":
					membership.Expansions[0].Source.NodeID = "other-source"
				case "missing_member":
					membership.Expansions[0].Members = membership.Expansions[0].Members[:1]
				case "membership_other_generation":
					membership.Expansions[0].SourceGeneration++
				case "membership_other_body":
					membership.Expansions[0].BodyHash = "another-accepted-body"
				case "membership_unsupported":
					err = &apierr.Error{Code: hosterr.VersionUnsupported, Message: "controller predates replay membership"}
				}
				executorStore = jobBoundReplayStore{executionHostFixtureState: s, own: input.NodeID, recovery: job.OnFailureOf, membership: membership, err: err}
			}
			executor, err := NewNodeExecutor(ExecutorDependencies{
				Store: executorStore, Start: func(_ context.Context, in NodeInput, _ ExecutorActivity) (ExecutorProcess, error) {
					sdk.input = in
					return process, nil
				},
				EnsureEngine: func(context.Context, engineid.Identity, releaseasset.Target) (engine.Resolved, error) {
					return input.Engine, nil
				},
				Masker: secrets.NewMasker(),
				ReadFailure: func(_ context.Context, ref runspec.NodeRef, generation int64) (*nodewire.JobFailure, error) {
					if recovery == nil || ref != s.nodes["peer"].Ref || runspec.ClaimGeneration(generation) != s.nodes["peer"].Generation {
						return nil, errors.New("undeclared recovery read")
					}
					return recovery, nil
				},
				ChildContext: func(ctx context.Context, _, _ time.Duration) (context.Context, context.CancelFunc, error) {
					child, cancel := context.WithCancel(ctx)
					return child, cancel, nil
				}, Validation: nodeproto.ValidationContext{
					Placement: nodeproto.PlacementLocal,
					Secrets:   noV2Secrets{},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			input.Entry = &source.Entry{Engine: input.Engine}
			before, _ := json.Marshal(s.snapshot)
			err = executor.Execute(t.Context(), input)
			// safety: a job-bound host's membership covers only its own ancestry, so replaying another source fails closed.
			ok := mode == "accepted_names" || mode == "cross_group" || mode == "duplicate_source" || mode == "nested" || crossSource && !jobBound
			if ok {
				want := []string{"target", "peers", "empty"}
				if crossSource {
					want = []string{"target", "empty", "peers"}
				}
				if mode == "nested" {
					want = []string{"ancestors", "target", "peers", "empty"}
				}
				if err != nil || !reflect.DeepEqual(calls, want) {
					t.Fatalf("replay calls=%v error=%v", calls, err)
				}
			} else if err == nil {
				t.Fatal("changed expansion reached execution")
			} else {
				want := hosterr.PlanDrift
				if mode == "membership_unsupported" {
					want = hosterr.VersionUnsupported
				}
				var failure *apierr.Error
				if !errors.As(err, &failure) || failure.Code != want {
					t.Fatalf("changed expansion returned %v, want %s", err, want)
				}
			}
			for _, record := range trace {
				if !ok && record == "body:1" {
					t.Fatal("changed expansion reached the body")
				}
			}
			if !sdk.closed || !sdk.cleaned {
				t.Fatal("replay did not join the SDK process")
			}
			after, _ := json.Marshal(s.snapshot)
			if !bytes.Equal(before, after) {
				t.Fatal("replay changed persisted topology")
			}
		})
	}
}

// safety: like an award-bound client, this store returns its own row in full, its recovery source without a
// declaration, and nothing else; membership stands in for the controller's replay projection.
type jobBoundReplayStore struct {
	*executionHostFixtureState
	own, recovery string
	membership    runstate.ReplayMembership
	err           error
}

func (s jobBoundReplayStore) ReadNode(ctx context.Context, ref runspec.NodeRef) (runstate.NodeRow, error) {
	row, err := s.executionHostFixtureState.ReadNode(ctx, ref)
	switch {
	case string(ref.NodeID) == s.own:
		return row, err
	case s.recovery != "" && string(ref.NodeID) == s.recovery && err == nil:
		return runstate.NodeRow{Ref: row.Ref, Status: row.Status, Outcome: row.Outcome, Generation: row.Generation}, nil
	}
	return runstate.NodeRow{}, &apierr.Error{Code: hosterr.Forbidden, Message: "operation is outside the local host award"}
}

func (s jobBoundReplayStore) ReadReplayMembership(context.Context) (runstate.ReplayMembership, bool, error) {
	return s.membership, true, s.err
}

func replayMembershipOracle(snapshot store.RunSnapshot, node string) (runstate.ReplayMembership, error) {
	var out runstate.ReplayMembership
	for id := node; ; {
		found := false
		for _, expansion := range snapshot.Expansions {
			var plan nodewire.PlanDoc
			if err := json.Unmarshal(expansion.Body, &plan); err != nil {
				return out, err
			}
			members := make([]string, 0, len(plan.Jobs))
			for _, job := range plan.Jobs {
				members = append(members, job.ID)
			}
			if slices.Contains(members, id) {
				out.Expansions = append(out.Expansions, runstate.ReplayExpansion{Source: expansion.Source, SourceGeneration: expansion.SourceGeneration, BodyHash: expansion.BodyHash, Members: members})
				id, found = string(expansion.Source.NodeID), true
				break
			}
		}
		if !found {
			return out, nil
		}
	}
}
