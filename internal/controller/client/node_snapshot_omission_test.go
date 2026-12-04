package client

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type nodeSnapshotFixtureData struct {
	request   runspec.SealedRequest
	spec      runspec.Spec
	plan      json.RawMessage
	planHash  runspec.Hash
	gen       int64
	identity  string
	fullBody  string
	omitBody  string
	otherSpec runspec.Spec
}

func newNodeSnapshotFixtureData(t *testing.T) nodeSnapshotFixtureData {
	t.Helper()
	commit := "0123456789abcdef0123456789abcdef01234567"
	req := runspec.Request{
		Version:  1,
		Team:     "a",
		Pipeline: "deploy",
		Mode:     runspec.IntakeExecute,
		Dispatch: runspec.DispatchController,
		Origin:   runspec.OriginTrigger,
		Git: runspec.Git{
			Repository: runspec.Repository{Key: "gh:42"},
			SHA:        commit,
		},
		Source: runspec.Source{
			Ref: commit,
		},
		RequestedArgs: map[string]string{"target": "staging"},
		SecretArgs:    runspec.Optional[[]string]{Set: true, Value: []string{}},
	}
	sealedReq, err := runspec.SealRequest(req, runspec.IntakeFacts{
		RunID:      "run",
		AdmittedAt: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	planDoc := nodewire.PlanDoc{
		Jobs: []nodewire.JobSpec{{ID: "job-1", Steps: []nodewire.StepSpec{{ID: "step-1"}}}},
	}
	planBytes, err := json.Marshal(planDoc)
	if err != nil {
		t.Fatal(err)
	}
	planRaw := json.RawMessage(planBytes)
	planHash, err := runspec.CanonicalHash(planRaw)
	if err != nil {
		t.Fatal(err)
	}
	resolved := runspec.Resolved{
		Args:        map[string]string{"target": "staging"},
		SecretArgs:  []string{},
		SecretNames: []string{"DEPLOY_KEY"},
		SecretRegistration: runspec.SecretRegistration{
			Version: 1,
		},
	}
	sealedSpec, err := runspec.SealSpec(runspec.SealInput{
		Request:  sealedReq,
		Plan:     planRaw,
		Resolved: resolved,
		Now:      time.Date(2026, 12, 3, 0, 0, 1, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	otherResolved := resolved
	otherResolved.Args = map[string]string{"target": "production"}
	otherSpec, err := runspec.SealSpec(runspec.SealInput{
		Request:  sealedReq,
		Plan:     planRaw,
		Resolved: otherResolved,
		Now:      time.Date(2026, 12, 3, 0, 0, 1, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	const gen int64 = 7
	id := localhostwire.AcceptedIdentity{
		RunID:       "run",
		RequestHash: string(sealedReq.Hash),
		SpecHash:    string(sealedSpec.Hash),
		PlanHash:    string(planHash),
		Generation:  gen,
	}
	if !id.Valid() {
		t.Fatalf("invalid fixture identity: %+v", id)
	}
	snap := localhostwire.LocalNodeSnapshot{
		RunSnapshot: runstate.RunSnapshot{
			Run: runstate.RunRow{
				Execution: runstate.Execution{
					ID:       "run",
					StateSeq: 5,
					Request:  sealedReq,
					Spec:     &sealedSpec,
					Plan:     planRaw,
					PlanHash: string(planHash),
				},
			},
		},
	}
	fullBytes, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	snap.Run.Spec = nil
	snap.Run.Plan = nil
	omitBytes, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	return nodeSnapshotFixtureData{
		request:   sealedReq,
		spec:      sealedSpec,
		plan:      planRaw,
		planHash:  planHash,
		gen:       gen,
		identity:  id.Format(),
		fullBody:  string(fullBytes),
		omitBody:  string(omitBytes),
		otherSpec: otherSpec,
	}
}

var testNodeBearer = capability.ControllerPrefix + base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

func newNodeTestClient(t *testing.T, transport engineTransport) *LocalHostClient {
	t.Helper()
	c, err := NewNodeHostClient(EngineOptions{
		URL:    "http://controller",
		HTTP:   &http.Client{Transport: transport},
		Bearer: func(context.Context) (string, error) { return testNodeBearer, nil },
	}, "run", "job-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

// perf: a seeded node host omits spec and plan from the first snapshot read, validates full
// replies if the controller stops omitting, and skips a redundant snapshot read in ProcessClient.
func TestNodeSnapshotSeededOmissionAndFallback(t *testing.T) {
	f := newNodeSnapshotFixtureData(t)

	t.Run("seeded host omits on first read then accepts full fallback", func(t *testing.T) {
		var sent []string
		reads := 0
		now := time.Date(2026, 12, 3, 0, 1, 0, 0, time.UTC)
		exp := now.Add(time.Hour)
		nodePrincipal := capability.Principal{
			Class:     capability.CredentialBearer,
			Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "cap-node"},
			Capability: capability.Capability{
				Prefix:    "cap-node",
				Team:      "a",
				Audience:  capability.Controller,
				Subject:   capability.Subject{Kind: capability.SubjectMachine, ID: "pod-1"},
				Unit:      capability.UnitNode,
				UnitID:    "run:job-1",
				Purpose:   capability.PurposeWork,
				Issuance:  capability.Award,
				Delivery:  capability.DeliveryDirect,
				Grants:    []capability.Grant{capability.NodeReport},
				Binding:   capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job-1", Generation: 1, Holder: "pod-1"},
				IssuedAt:  now.Add(-time.Minute),
				ExpiresAt: &exp,
			},
		}
		digest := sha256.Sum256([]byte(testNodeBearer))
		c := newNodeTestClient(t, func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/v1/runs/run/local-host/nodes/job-1/authentication" {
				body, _ := json.Marshal(localhostwire.LocalAuthentication{
					Digests: [][32]byte{digest},
					Snapshot: capability.AuthenticationSnapshot{
						Now: now,
						Authorities: []capability.AuthorityState{{
							Principal: nodePrincipal,
						}},
						Binding: capability.BindingState{
							Current:        nodePrincipal.Capability.Binding,
							LeaseExpiresAt: exp,
						},
					},
				})
				return engineResponse(http.StatusOK, string(body)), nil
			}
			reads++
			sent = append(sent, r.Header.Get(localhostwire.AcceptedHeldHeader))
			if reads == 1 {
				resp := engineResponse(http.StatusOK, f.omitBody)
				resp.Header.Set(localhostwire.AcceptedOmittedHeader, f.identity)
				return resp, nil
			}
			return engineResponse(http.StatusOK, f.fullBody), nil
		})
		c.SeedAccepted("run", f.request, f.spec, f.plan, f.planHash, f.gen)

		first, err := c.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatalf("first read (omitted): %v", err)
		}
		if first.Run.Spec == nil || !reflect.DeepEqual(*first.Run.Spec, f.spec) || string(first.Run.Plan) != string(f.plan) {
			t.Fatalf("first read did not restore held documents")
		}

		second, err := c.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatalf("second read (full fallback): %v", err)
		}
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("full fallback snapshot differed from omitted snapshot")
		}
		if want := []string{f.identity, f.identity}; !reflect.DeepEqual(sent, want) {
			t.Fatalf("sent held headers = %q, want %q", sent, want)
		}

		// perf: ProcessClient must reuse verified immutable inputs without another snapshot read.
		readsBeforeProcess := reads
		pc, err := c.ProcessClient(t.Context(), nodePrincipal, "job-1")
		if err != nil {
			t.Fatalf("ProcessClient: %v", err)
		}
		if reads != readsBeforeProcess {
			t.Fatalf("ProcessClient made %d extra snapshot reads, want 0", reads-readsBeforeProcess)
		}
		if !reflect.DeepEqual(pc.SecretNames(), f.spec.Resolved.SecretNames) || !reflect.DeepEqual(pc.request, f.request.Request) {
			t.Fatalf("ProcessClient inputs differed: secrets=%v", pc.SecretNames())
		}
	})

	t.Run("unseeded host learns identity from full response and omits on second read", func(t *testing.T) {
		var sent []string
		reads := 0
		c := newNodeTestClient(t, func(r *http.Request) (*http.Response, error) {
			reads++
			sent = append(sent, r.Header.Get(localhostwire.AcceptedHeldHeader))
			if reads == 1 {
				resp := engineResponse(http.StatusOK, f.fullBody)
				resp.Header.Set(localhostwire.AcceptedGenerationHeader, "7")
				return resp, nil
			}
			resp := engineResponse(http.StatusOK, f.omitBody)
			resp.Header.Set(localhostwire.AcceptedOmittedHeader, f.identity)
			return resp, nil
		})
		first, err := c.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatalf("first read: %v", err)
		}
		second, err := c.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatalf("second read: %v", err)
		}
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("second omitted read differed from first full read")
		}
		if want := []string{"", f.identity}; !reflect.DeepEqual(sent, want) {
			t.Fatalf("sent headers = %q, want %q", sent, want)
		}
	})
}

// safety: any omission header mismatch, malformed/duplicate header, unexpected omission, or
// altered full document fails closed on the first attempt without retrying or leaking seals.
func TestNodeSnapshotRefusesInvalidOmissions(t *testing.T) {
	f := newNodeSnapshotFixtureData(t)

	otherID := localhostwire.AcceptedIdentity{
		RunID:       "run",
		RequestHash: string(f.request.Hash),
		SpecHash:    string(f.otherSpec.Hash),
		PlanHash:    string(f.planHash),
		Generation:  f.gen,
	}.Format()
	otherGenID := localhostwire.AcceptedIdentity{
		RunID:       "run",
		RequestHash: string(f.request.Hash),
		SpecHash:    string(f.spec.Hash),
		PlanHash:    string(f.planHash),
		Generation:  f.gen + 1,
	}.Format()
	otherRunID := localhostwire.AcceptedIdentity{
		RunID:       "source-run",
		RequestHash: string(f.request.Hash),
		SpecHash:    string(f.spec.Hash),
		PlanHash:    string(f.planHash),
		Generation:  f.gen,
	}.Format()

	otherFullSnap := localhostwire.LocalNodeSnapshot{
		RunSnapshot: runstate.RunSnapshot{
			Run: runstate.RunRow{
				Execution: runstate.Execution{
					ID:       "run",
					StateSeq: 5,
					Request:  f.request,
					Spec:     &f.otherSpec,
					Plan:     f.plan,
					PlanHash: string(f.planHash),
				},
			},
		},
	}
	otherFullBytes, err := json.Marshal(otherFullSnap)
	if err != nil {
		t.Fatal(err)
	}

	otherPlanFullSnap := localhostwire.LocalNodeSnapshot{
		RunSnapshot: runstate.RunSnapshot{
			Run: runstate.RunRow{
				Execution: runstate.Execution{
					ID:       "run",
					StateSeq: 5,
					Request:  f.request,
					Spec:     &f.spec,
					Plan:     json.RawMessage(`{"jobs":[]}`),
					PlanHash: string(f.planHash),
				},
			},
		},
	}
	otherPlanFullBytes, err := json.Marshal(otherPlanFullSnap)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name           string
		seed           bool
		body           string
		omittedHeaders []string
		genHeader      string
	}{
		{
			name:           "omitted before anything held",
			seed:           false,
			body:           f.omitBody,
			omittedHeaders: []string{f.identity},
		},
		{
			name:           "omitted with different spec hash",
			seed:           true,
			body:           f.omitBody,
			omittedHeaders: []string{otherID},
		},
		{
			name:           "omitted with different generation",
			seed:           true,
			body:           f.omitBody,
			omittedHeaders: []string{otherGenID},
		},
		{
			name:           "omitted with different execution run id",
			seed:           true,
			body:           f.omitBody,
			omittedHeaders: []string{otherRunID},
		},
		{
			name:           "omitted header present with non-null spec and plan",
			seed:           true,
			body:           f.fullBody,
			omittedHeaders: []string{f.identity},
		},
		{
			name:           "malformed omitted header",
			seed:           true,
			body:           f.omitBody,
			omittedHeaders: []string{"not-an-identity"},
		},
		{
			name:           "duplicate omitted headers",
			seed:           true,
			body:           f.omitBody,
			omittedHeaders: []string{f.identity, f.identity},
		},
		{
			name: "full response missing spec and plan without omission header",
			seed: true,
			body: f.omitBody,
		},
		{
			name: "full response spec differs from held copy",
			seed: true,
			body: string(otherFullBytes),
		},
		{
			name: "full response plan differs from held copy",
			seed: true,
			body: string(otherPlanFullBytes),
		},
		{
			name:      "full response generation header differs from held copy",
			seed:      true,
			body:      f.fullBody,
			genHeader: "99",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := newNodeTestClient(t, func(*http.Request) (*http.Response, error) {
				calls++
				resp := engineResponse(http.StatusOK, tc.body)
				for _, v := range tc.omittedHeaders {
					resp.Header.Add(localhostwire.AcceptedOmittedHeader, v)
				}
				if tc.genHeader != "" {
					resp.Header.Set(localhostwire.AcceptedGenerationHeader, tc.genHeader)
				}
				return resp, nil
			})
			if tc.seed {
				c.SeedAccepted("run", f.request, f.spec, f.plan, f.planHash, f.gen)
			}
			_, err := c.ReadSnapshot(t.Context(), "run")
			if err == nil {
				t.Fatalf("ReadSnapshot unexpectedly succeeded for %q", tc.name)
			}
			if calls != 1 {
				t.Fatalf("expected 1 HTTP call (no retry loop), got %d", calls)
			}
			msg := err.Error()
			for _, seal := range []string{string(f.request.Hash), string(f.spec.Hash), string(f.planHash), string(f.otherSpec.Hash)} {
				if strings.Contains(msg, seal) {
					t.Fatalf("error message leaked seal %q: %s", seal, msg)
				}
			}
		})
	}
}

// safety: mutating returned snapshots or SeedAccepted inputs never alters the private held copy,
// and Close discards retained documents and verified process inputs.
func TestNodeSnapshotHeldDocumentsStayPrivate(t *testing.T) {
	f := newNodeSnapshotFixtureData(t)
	c := newNodeTestClient(t, func(r *http.Request) (*http.Response, error) {
		if r.Header.Get(localhostwire.AcceptedHeldHeader) == f.identity {
			resp := engineResponse(http.StatusOK, f.omitBody)
			resp.Header.Set(localhostwire.AcceptedOmittedHeader, f.identity)
			return resp, nil
		}
		return engineResponse(http.StatusOK, f.fullBody), nil
	})
	seedSpec := *deepCopy(&f.spec)
	seedPlan := append(json.RawMessage(nil), f.plan...)
	c.SeedAccepted("run", f.request, seedSpec, seedPlan, f.planHash, f.gen)
	seedSpec.Resolved.Args["target"] = "mutated-input"
	seedPlan[0] = 'X'

	first, err := c.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	first.Run.Spec.Resolved.Args["target"] = "mutated-first"
	first.Run.Plan[0] = 'Y'

	second, err := c.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if second.Run.Spec.Resolved.Args["target"] != "staging" || string(second.Run.Plan) != string(f.plan) {
		t.Fatalf("private held copy mutated: args=%v plan=%s", second.Run.Spec.Resolved.Args, string(second.Run.Plan))
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := c.verifiedProcessInputs(); ok {
		t.Fatal("verifiedProcessInputs remained available after Close")
	}
	if c.heldAccepted() != "" {
		t.Fatal("heldAccepted remained set after Close")
	}
}

func TestNodeSnapshotNeverSeedsMismatchedExecutionRunOrLegacyMasking(t *testing.T) {
	f := newNodeSnapshotFixtureData(t)

	t.Run("source execution run refused for retry client", func(t *testing.T) {
		var gotHeader string
		c := newNodeTestClient(t, func(r *http.Request) (*http.Response, error) {
			gotHeader = r.Header.Get(localhostwire.AcceptedHeldHeader)
			return engineResponse(http.StatusOK, f.fullBody), nil
		})
		c.SeedAccepted("source-run", f.request, f.spec, f.plan, f.planHash, f.gen)
		if c.heldAccepted() != "" {
			t.Fatalf("source-run held copy was seeded on another execution run: %q", c.heldAccepted())
		}
		snapshot, err := c.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatal(err)
		}
		if gotHeader != "" || snapshot.Run.Spec == nil {
			t.Fatal("client did not fall back to full read after refusing foreign execution run seed")
		}
	})

	t.Run("legacy masking seal version 0 refused without rehashing", func(t *testing.T) {
		legacySpec := *deepCopy(&f.spec)
		legacySpec.Resolved.SecretRegistration.Version = 0
		var gotHeader string
		c := newNodeTestClient(t, func(r *http.Request) (*http.Response, error) {
			gotHeader = r.Header.Get(localhostwire.AcceptedHeldHeader)
			return engineResponse(http.StatusOK, f.fullBody), nil
		})
		c.SeedAccepted("run", f.request, legacySpec, f.plan, f.planHash, f.gen)
		if c.heldAccepted() != "" {
			t.Fatalf("legacy spec was seeded: %q", c.heldAccepted())
		}
		if _, err := c.ReadSnapshot(t.Context(), "run"); err != nil {
			t.Fatal(err)
		}
		if gotHeader != "" {
			t.Fatalf("sent held header %q for legacy spec", gotHeader)
		}
	})
}

// safety: requests carrying secret or unclassified arguments are never seeded for omission.
func TestNodeSnapshotNeverSeedsSecretArgsRequest(t *testing.T) {
	f := newNodeSnapshotFixtureData(t)
	secretReq := f.request.Request
	secretReq.SecretArgs = runspec.Optional[[]string]{Set: true, Value: []string{"target"}}
	sealedSecret, err := runspec.SealRequest(secretReq, runspec.IntakeFacts{
		RunID:      "run",
		AdmittedAt: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	secretSpec, err := runspec.SealSpec(runspec.SealInput{
		Request: sealedSecret,
		Plan:    f.plan,
		Resolved: runspec.Resolved{
			Args:               map[string]string{"target": "staging"},
			SecretArgs:         []string{"target"},
			SecretRegistration: runspec.SecretRegistration{Version: 1},
		},
		Now: time.Date(2026, 12, 3, 0, 0, 1, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotHeader string
	c := newNodeTestClient(t, func(r *http.Request) (*http.Response, error) {
		gotHeader = r.Header.Get(localhostwire.AcceptedHeldHeader)
		return engineResponse(http.StatusOK, f.fullBody), nil
	})
	c.SeedAccepted("run", sealedSecret, secretSpec, f.plan, f.planHash, f.gen)
	if c.heldAccepted() != "" {
		t.Fatalf("secret-arg request was seeded: %q", c.heldAccepted())
	}
	if _, err := c.ReadSnapshot(t.Context(), "run"); err != nil {
		t.Fatal(err)
	}
	if gotHeader != "" {
		t.Fatalf("sent held header %q for secret-arg request", gotHeader)
	}
}
