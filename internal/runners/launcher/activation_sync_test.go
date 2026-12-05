package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func seedLauncherActivationWorkStore(t *testing.T) (*cloudResourceFixture, string) {
	t.Helper()
	e, tenant := cloudResourceStore(t)
	run, err := tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	labels := func(label string) runspec.Setting[[]string] {
		return runspec.Setting[[]string]{Optional: runspec.Optional[[]string]{Set: true, Value: []string{label}}}
	}
	run.Request.Request.Dispatch = runspec.DispatchController
	run.Request.Request.Git.SHA = strings.Repeat("a", 40)
	run.Request.Request.Source.Location = runspec.SourceLocation{RemoteURL: "https://github.com/team/repo", PipelineDir: ".sparkwing"}
	run.Request.Request.Options.Requires = labels("sparkwing-2cpu")
	reqBody, err := json.Marshal(run.Request)
	if err != nil {
		t.Fatal(err)
	}
	cloudResourceSQL(t, e.Store, `UPDATE runs SET dispatch='controller',request_json=?`, reqBody)
	cloudResourceSQL(t, e.Store, `UPDATE triggers SET unit_kind='plan'`)
	sealed := runspec.Spec{
		Request: run.Request,
		Resolved: runspec.Resolved{
			Engine:   engineid.Identity{Version: "v1.2.3", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.2.3"}, ManifestDigest: strings.Repeat("b", 64)},
			Settings: runspec.ExecutionSettings{Options: runspec.Options{Requires: labels("sparkwing-2cpu")}},
			Guards:   runspec.Guards{Passed: true},
		},
	}
	specBody, err := json.Marshal(sealed)
	if err != nil {
		t.Fatal(err)
	}
	execBody, err := json.Marshal(runspec.JobExecutionSettings{Requires: labels("sparkwing-2cpu")})
	if err != nil {
		t.Fatal(err)
	}
	cloudResourceSQL(t, e.Store, `UPDATE runs SET sealed_at=1,spec_json=?,spec_hash='spec',plan_json=?,plan_hash='plan'`, specBody, []byte(`{"jobs":[{"id":"job"}]}`))
	if err := teststore.SeedTriggerClaim(e.Store, t.Context(), "a", "run", runstate.Actor{
		CapabilityPrefix: "owner",
		NodeFence:        runspec.NodeFence{RunID: "run", Holder: "owner", Generation: 1},
	}, time.Now().Add(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	cloudResourceSQL(t, e.Store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES ('a','run','job','pending',1,?,?)`, []byte(`{"id":"job"}`), execBody)
	raw := cloudResourceRoot(t, e)
	e.RunnerPolicy = cloudResourcePolicy(func(context.Context, string) error { return nil })
	return e, raw
}

func TestLauncherActivationSyncSimulatedLegacyAndCompactHTTPParity(t *testing.T) {
	type launchOutcome struct {
		state           CloudJobState
		suspended       bool
		activeDeadline  int64
		deadlineAnn     string
		activationPosts int
		sawCompactWire  bool
		sawLegacyWire   bool
	}

	runMode := func(t *testing.T, mode string) launchOutcome {
		t.Helper()
		e, raw := seedLauncherActivationWorkStore(t)
		handler := controller.New(e.Store, nil).WithEngineController(e.EngineController).Handler()

		var activationPosts int
		var sawCompactWire, sawLegacyWire bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			isActivation := false
			if r.URL.Path == "/api/v1/launcher/sync" {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				var req controllerwire.LauncherSyncRequest
				if err := json.Unmarshal(body, &req); err == nil && len(req.Activations) > 0 {
					isActivation = true
					activationPosts++
				}
				if mode == "simulated_legacy_launcher_wire" || mode == "simulated_legacy_controller_wire" {
					r.Header.Del(controllerwire.LauncherSyncResponseFormatHeader)
				}
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			if isActivation {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
					t.Error(err)
				}
				if _, ok := fields["activated_v1"]; ok {
					sawCompactWire = true
				} else {
					sawLegacyWire = true
				}
			}
			for key, vals := range rec.Header() {
				for _, val := range vals {
					w.Header().Add(key, val)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		}))
		defer server.Close()

		wire, err := client.NewEngineClient(client.EngineOptions{
			URL:      server.URL,
			Launcher: true,
			Bearer:   func(context.Context) (string, error) { return raw, nil },
			HTTP:     server.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		control, err := NewControllerControl(wire, controllerwire.ClaimRequest{RunnerVersion: "v1", Kinds: []capability.UnitKind{capability.UnitNode}})
		if err != nil {
			t.Fatal(err)
		}
		var capturedState CloudJobState
		recordingControl := activationStateRecorder{
			CloudControl: control,
			onActivation: func(state CloudJobState) {
				capturedState = state
			},
		}

		l, kube, _, _ := fixture()
		l.Control = recordingControl
		l.Config.ControllerURL = server.URL

		claimed, err := l.LaunchOne(t.Context())
		if err != nil || !claimed {
			t.Fatalf("mode=%s LaunchOne claimed=%v err=%v", mode, claimed, err)
		}

		jobs, err := kube.BatchV1().Jobs("cloud").List(t.Context(), metav1.ListOptions{})
		if err != nil || len(jobs.Items) != 1 {
			t.Fatalf("mode=%s jobs=%d err=%v", mode, len(jobs.Items), err)
		}
		job := jobs.Items[0]
		if job.Spec.Suspend == nil || *job.Spec.Suspend {
			t.Fatalf("mode=%s Job remained suspended after activation sync", mode)
		}
		if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds <= 0 {
			t.Fatalf("mode=%s missing activeDeadlineSeconds: %v", mode, job.Spec.ActiveDeadlineSeconds)
		}

		secrets, err := kube.CoreV1().Secrets("cloud").List(t.Context(), metav1.ListOptions{})
		if err != nil || len(secrets.Items) != 1 {
			t.Fatalf("mode=%s secrets=%d err=%v", mode, len(secrets.Items), err)
		}
		bootstrapToken := string(secrets.Items[0].Data["bootstrap"])
		bootstrapClient, err := client.NewEngineClient(client.EngineOptions{
			URL:    server.URL,
			Bearer: func(context.Context) (string, error) { return bootstrapToken, nil },
			HTTP:   server.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		exchanged, err := bootstrapClient.Exchange(t.Context())
		if err != nil {
			t.Fatalf("mode=%s bootstrap exchange failed: %v", mode, err)
		}
		if exchanged.Claim.Delivery != capability.DeliveryDirect || exchanged.Claim.CloudResources == nil || exchanged.Claim.CloudResources.Cores != 2 || exchanged.Claim.CloudResources.MemoryBytes != store.CPUClassMemoryBytes(2) {
			t.Fatalf("mode=%s unexpected exchanged claim: %+v", mode, exchanged.Claim)
		}
		if _, err := bootstrapClient.Exchange(t.Context()); err == nil {
			t.Fatalf("mode=%s second bootstrap exchange succeeded", mode)
		}

		return launchOutcome{
			state:           capturedState,
			suspended:       *job.Spec.Suspend,
			activeDeadline:  *job.Spec.ActiveDeadlineSeconds,
			deadlineAnn:     job.Annotations[deadlineAnnotation],
			activationPosts: activationPosts,
			sawCompactWire:  sawCompactWire,
			sawLegacyWire:   sawLegacyWire,
		}
	}

	oldLauncher := runMode(t, "simulated_legacy_launcher_wire")
	oldController := runMode(t, "simulated_legacy_controller_wire")
	newBoth := runMode(t, "compact_activation_v1_wire")

	if oldLauncher.activationPosts != 1 || !oldLauncher.sawLegacyWire || oldLauncher.sawCompactWire {
		t.Fatalf("simulated_legacy_launcher_wire=%+v", oldLauncher)
	}
	if oldController.activationPosts != 1 || !oldController.sawLegacyWire || oldController.sawCompactWire {
		t.Fatalf("simulated_legacy_controller_wire=%+v", oldController)
	}
	if newBoth.activationPosts != 1 || !newBoth.sawCompactWire || newBoth.sawLegacyWire {
		t.Fatalf("compact_activation_v1_wire=%+v", newBoth)
	}

	for name, other := range map[string]launchOutcome{
		"simulated_legacy_launcher_wire":   oldLauncher,
		"simulated_legacy_controller_wire": oldController,
	} {
		if other.suspended != newBoth.suspended {
			t.Fatalf("%s suspend mismatch: got=%v compact=%v", name, other.suspended, newBoth.suspended)
		}
		if other.state.Delete != newBoth.state.Delete || other.state.Deferred != newBoth.state.Deferred {
			t.Fatalf("%s state flags mismatch: got=%+v compact=%+v", name, other.state, newBoth.state)
		}
		if !reflect.DeepEqual(other.state.Resources, newBoth.state.Resources) {
			t.Fatalf("%s resources mismatch: got=%+v compact=%+v", name, other.state.Resources, newBoth.state.Resources)
		}
		if other.state.LeaseExpiresAt.IsZero() || newBoth.state.LeaseExpiresAt.IsZero() {
			t.Fatalf("%s zero lease expiry: got=%v compact=%v", name, other.state.LeaseExpiresAt, newBoth.state.LeaseExpiresAt)
		}
		if newBoth.deadlineAnn == "" || other.deadlineAnn == "" {
			t.Fatalf("%s missing deadline annotation: got=%q compact=%q", name, other.deadlineAnn, newBoth.deadlineAnn)
		}
		diff := other.activeDeadline - newBoth.activeDeadline
		if diff < -5 || diff > 5 {
			t.Fatalf("%s activeDeadlineSeconds diverged: got=%d compact=%d", name, other.activeDeadline, newBoth.activeDeadline)
		}
	}
}

type activationStateRecorder struct {
	CloudControl
	onActivation func(CloudJobState)
}

func (r activationStateRecorder) Sync(ctx context.Context, observations []CloudJobObservation) ([]CloudJobState, error) {
	states, err := r.CloudControl.Sync(ctx, observations)
	if err == nil {
		for i, obs := range observations {
			if obs.Activation != nil && i < len(states) {
				r.onActivation(states[i])
			}
		}
	}
	return states, err
}

func TestControllerSyncCompactTimezonesBindingDriftAndRetryBoundary(t *testing.T) {
	utcDeadline := time.Date(2100, 1, 2, 12, 0, 0, 0, time.UTC)
	leaseExpiry := utcDeadline.Add(30 * time.Minute)
	baseBinding := CloudJobBinding{
		Kind:                   CloudWork,
		UnitID:                 "awarded-unit",
		Team:                   "awarded-team",
		RunID:                  "run-1",
		NodeID:                 "job-1",
		Holder:                 "server-holder",
		Generation:             3,
		Attempt:                0,
		OwnerDeadline:          utcDeadline,
		AttemptDeadline:        utcDeadline.Add(-5 * time.Minute),
		ParentCapabilityExpiry: utcDeadline.Add(time.Hour),
	}
	makeObs := func(b CloudJobBinding) CloudJobObservation {
		name := jobName(b)
		return CloudJobObservation{
			Binding:      b,
			JobNamespace: "cloud",
			JobName:      name,
			JobUID:       "job-uid",
			NodeUID:      "node-uid",
			Unheld:       true,
			Activation: &CloudNodeReservation{
				RequestedClass: "2",
				GrantedClass:   "2",
				NodeName:       "node-1",
				NodeUID:        "node-uid",
				Team:           b.Team,
				JobName:        name,
				ReservationID:  "res-1",
				Award:          b.LeaseRef(),
			},
		}
	}

	makeJSON := func(t *testing.T, item map[string]any) string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"awards":       []any{},
			"retired":      []any{},
			"activated_v1": []any{item},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	baseItem := func() map[string]any {
		return map[string]any{
			"award": map[string]any{
				"kind":       "node",
				"id":         baseBinding.UnitID,
				"holder":     baseBinding.Holder,
				"generation": int64(baseBinding.Generation),
			},
			"team":                     baseBinding.Team,
			"run_id":                   string(baseBinding.RunID),
			"job_id":                   string(baseBinding.NodeID),
			"attempt":                  int(baseBinding.Attempt),
			"owner_deadline":           baseBinding.OwnerDeadline.Format(time.RFC3339Nano),
			"attempt_deadline":         baseBinding.AttemptDeadline.Format(time.RFC3339Nano),
			"parent_capability_expiry": baseBinding.ParentCapabilityExpiry.Format(time.RFC3339Nano),
			"lease_expires_at":         leaseExpiry.Format(time.RFC3339Nano),
			"cloud_resources":          map[string]any{"cores": 2.0, "memory_bytes": int64(4 << 30)},
		}
	}

	newClientControl := func(t *testing.T, rt func(*http.Request) (*http.Response, error)) *ControllerControl {
		t.Helper()
		wire, err := client.NewEngineClient(client.EngineOptions{
			URL:      "https://controller.example",
			Launcher: true,
			Bearer:   func(context.Context) (string, error) { return "swk_test", nil },
			HTTP:     &http.Client{Transport: cloudResourceTransport(rt)},
		})
		if err != nil {
			t.Fatal(err)
		}
		control, err := NewControllerControl(wire, controllerwire.ClaimRequest{RunnerVersion: "v1", Kinds: []capability.UnitKind{capability.UnitNode}})
		if err != nil {
			t.Fatal(err)
		}
		return control
	}

	t.Run("equal_instants_different_timezones", func(t *testing.T) {
		plusTwo := time.FixedZone("UTC+2", 2*3600)
		minusFive := time.FixedZone("UTC-5", -5*3600)
		item := baseItem()
		item["owner_deadline"] = baseBinding.OwnerDeadline.In(plusTwo).Format(time.RFC3339Nano)
		item["attempt_deadline"] = baseBinding.AttemptDeadline.In(minusFive).Format(time.RFC3339Nano)
		item["parent_capability_expiry"] = baseBinding.ParentCapabilityExpiry.In(plusTwo).Format(time.RFC3339Nano)
		body := makeJSON(t, item)
		posts := 0
		control := newClientControl(t, func(*http.Request) (*http.Response, error) {
			posts++
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		states, err := control.Sync(t.Context(), []CloudJobObservation{makeObs(baseBinding)})
		if err != nil || posts != 1 || len(states) != 1 || states[0].Delete || states[0].Resources == nil || states[0].Resources.Cores != 2 || !states[0].LeaseExpiresAt.Equal(leaseExpiry) {
			t.Fatalf("timezone parity failed: states=%+v posts=%d err=%v", states, posts, err)
		}
	})

	t.Run("zero_deadlines_accept_omitted_and_null", func(t *testing.T) {
		zeroBinding := baseBinding
		zeroBinding.OwnerDeadline, zeroBinding.AttemptDeadline, zeroBinding.ParentCapabilityExpiry = time.Time{}, time.Time{}, time.Time{}
		item := baseItem()
		delete(item, "owner_deadline")
		item["attempt_deadline"] = nil
		delete(item, "parent_capability_expiry")
		body := makeJSON(t, item)
		control := newClientControl(t, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		states, err := control.Sync(t.Context(), []CloudJobObservation{makeObs(zeroBinding)})
		if err != nil || len(states) != 1 {
			t.Fatalf("zero deadlines failed: states=%+v err=%v", states, err)
		}
	})

	driftCases := []struct {
		name           string
		mutate         func(map[string]any)
		expectMismatch bool
	}{
		{name: "team", mutate: func(m map[string]any) { m["team"] = "other-team" }, expectMismatch: true},
		{name: "run_id", mutate: func(m map[string]any) { m["run_id"] = "other-run" }, expectMismatch: true},
		{name: "job_id", mutate: func(m map[string]any) { m["job_id"] = "other-job" }, expectMismatch: true},
		{name: "award_id", mutate: func(m map[string]any) { m["award"].(map[string]any)["id"] = "other-unit" }, expectMismatch: false},
		{name: "award_holder", mutate: func(m map[string]any) { m["award"].(map[string]any)["holder"] = "other-holder" }, expectMismatch: false},
		{name: "award_generation", mutate: func(m map[string]any) { m["award"].(map[string]any)["generation"] = 99 }, expectMismatch: false},
		{name: "attempt", mutate: func(m map[string]any) { m["attempt"] = 1 }, expectMismatch: true},
		{name: "owner_deadline", mutate: func(m map[string]any) { m["owner_deadline"] = utcDeadline.Add(time.Second).Format(time.RFC3339Nano) }, expectMismatch: true},
		{name: "attempt_deadline", mutate: func(m map[string]any) { m["attempt_deadline"] = utcDeadline.Format(time.RFC3339Nano) }, expectMismatch: true},
		{name: "parent_capability_expiry", mutate: func(m map[string]any) {
			m["parent_capability_expiry"] = utcDeadline.Add(2 * time.Hour).Format(time.RFC3339Nano)
		}, expectMismatch: true},
	}

	for _, tc := range driftCases {
		t.Run("drift_"+tc.name, func(t *testing.T) {
			item := baseItem()
			tc.mutate(item)
			body := makeJSON(t, item)
			posts := 0
			control := newClientControl(t, func(*http.Request) (*http.Response, error) {
				posts++
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			states, err := control.Sync(t.Context(), []CloudJobObservation{makeObs(baseBinding)})
			if posts != 1 || states != nil {
				t.Fatalf("posts=%d states=%+v want 1 post and nil state", posts, states)
			}
			var failure *apierr.Error
			if !errors.As(err, &failure) || failure.Code != apierr.ProtocolError {
				t.Fatalf("err=%v want apierr.ProtocolError", err)
			}
			if tc.expectMismatch && !errors.Is(err, errAwardMismatch) {
				t.Fatalf("err=%v want errors.Is(err, errAwardMismatch)", err)
			}
		})
	}

	t.Run("no_post_response_retry_even_with_capacity_ceiling", func(t *testing.T) {
		capBinding := baseBinding
		capBinding.UnitID = "cap-unit"
		capBinding.NodeID = "cap-job"
		capObs := CloudJobObservation{
			Binding: capBinding,
			JobName: jobName(capBinding),
			Unheld:  true,
			Capacity: &CloudCapacityObservation{
				Unconfigured: true,
				Ceiling:      &match.Resources{Cores: 2, MemoryBytes: store.CPUClassMemoryBytes(2)},
			},
		}
		item := baseItem()
		item["capability"] = "swk_unexpected"
		body := makeJSON(t, item)
		posts := 0
		control := newClientControl(t, func(*http.Request) (*http.Response, error) {
			posts++
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		states, err := control.Sync(t.Context(), []CloudJobObservation{makeObs(baseBinding), capObs})
		if posts != 1 || states != nil {
			t.Fatalf("response failure triggered retry or returned state: posts=%d states=%+v err=%v", posts, states, err)
		}
		var failure *apierr.Error
		if !errors.As(err, &failure) || failure.Code != apierr.ProtocolError {
			t.Fatalf("err=%v want apierr.ProtocolError", err)
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "explicit_ceiling_rejection", body: `{"error":{"code":"bad_request","message":"unknown field ceiling","details":{"unknown_field":"ceiling"}}}`},
		{name: "legacy_unknown_field_rejection", body: `{"error":{"code":"bad_request","message":"invalid engine request: body has a field this endpoint does not accept"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capBinding := baseBinding
			capBinding.UnitID = "cap-unit"
			capBinding.NodeID = "cap-job"
			capObs := CloudJobObservation{
				Binding: capBinding,
				JobName: jobName(capBinding),
				Unheld:  true,
				Capacity: &CloudCapacityObservation{
					Unconfigured: true,
					Ceiling:      &match.Resources{Cores: 2, MemoryBytes: store.CPUClassMemoryBytes(2)},
				},
			}
			posts := 0
			control := newClientControl(t, func(r *http.Request) (*http.Response, error) {
				posts++
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				var req controllerwire.LauncherSyncRequest
				if err := json.Unmarshal(data, &req); err != nil {
					t.Fatal(err)
				}
				if posts == 1 {
					if len(req.Capacity) != 1 || req.Capacity[0].Ceiling == nil {
						t.Fatalf("first POST missing ceiling: %+v", req.Capacity)
					}
					return &http.Response{
						StatusCode: http.StatusBadRequest,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(tc.body)),
					}, nil
				}
				if len(req.Capacity) != 1 || req.Capacity[0].Ceiling != nil {
					t.Fatalf("retry POST kept ceiling: %+v", req.Capacity)
				}
				retired, err := json.Marshal(controllerwire.LauncherSyncResponse{
					Awards:  []controllerwire.ClaimedUnit{},
					Retired: []capability.LeaseRef{capBinding.LeaseRef()},
				})
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(retired))}, nil
			})
			states, err := control.Sync(t.Context(), []CloudJobObservation{capObs})
			if err != nil || posts != 2 || len(states) != 1 || !states[0].Delete {
				t.Fatalf("ceiling fallback failed: posts=%d states=%+v err=%v", posts, states, err)
			}
		})
	}

	t.Run("unrelated_bad_request_with_ceiling_makes_one_post", func(t *testing.T) {
		capBinding := baseBinding
		capBinding.UnitID = "cap-unit"
		capBinding.NodeID = "cap-job"
		capObs := CloudJobObservation{
			Binding: capBinding,
			JobName: jobName(capBinding),
			Unheld:  true,
			Capacity: &CloudCapacityObservation{
				Unconfigured: true,
				Ceiling:      &match.Resources{Cores: 2, MemoryBytes: store.CPUClassMemoryBytes(2)},
			},
		}
		for _, tc := range []struct {
			name    string
			body    string
			startup bool
		}{
			{name: "different_unknown_field", body: `{"error":{"code":"bad_request","message":"invalid engine request: body has a field this endpoint does not accept","details":{"` + hosterr.DetailUnknownField + `":"startup"}}}`},
			{name: "validation_bad_request_without_details", body: `{"error":{"code":"bad_request","message":"invalid launcher observation"}}`},
			{name: "legacy_unknown_field_with_startup", body: `{"error":{"code":"bad_request","message":"invalid engine request: body has a field this endpoint does not accept"}}`, startup: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				posts := 0
				control := newClientControl(t, func(*http.Request) (*http.Response, error) {
					posts++
					return &http.Response{
						StatusCode: http.StatusBadRequest,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(tc.body)),
					}, nil
				})
				observations := []CloudJobObservation{capObs}
				if tc.startup {
					observation := makeObs(baseBinding)
					observation.Activation = nil
					observation.Startup = &capability.PodStartup{PodUID: "pod-uid"}
					observations = append(observations, observation)
				}
				states, err := control.Sync(t.Context(), observations)
				if err == nil || states != nil || posts != 1 {
					t.Fatalf("unrelated 400 retried or succeeded: posts=%d states=%+v err=%v", posts, states, err)
				}
			})
		}
	})

	t.Run("invalid_legacy_award_classified_as_protocol_error", func(t *testing.T) {
		invalidLegacy := wireAward(capability.UnitNode)
		invalidLegacy.Capability = ""
		invalidLegacy.Delivery = capability.DeliveryDirect
		binding, err := cloudBinding(wireAward(capability.UnitNode), capability.DeliveryBootstrap)
		if err != nil {
			t.Fatal(err)
		}
		control, err := NewControllerControl(launcherWireFake{
			sync: func(context.Context, controllerwire.LauncherSyncRequest) (controllerwire.LauncherSyncResponse, error) {
				return controllerwire.LauncherSyncResponse{
					Awards:  []controllerwire.ClaimedUnit{invalidLegacy},
					Retired: []capability.LeaseRef{},
				}, nil
			},
		}, controllerwire.ClaimRequest{RunnerVersion: "v1", Kinds: []capability.UnitKind{capability.UnitNode}})
		if err != nil {
			t.Fatal(err)
		}
		obs := CloudJobObservation{Binding: binding, JobNamespace: "cloud", JobName: jobName(binding), JobUID: "job-uid", NodeUID: "node-uid", Unheld: true}
		states, err := control.Sync(t.Context(), []CloudJobObservation{obs})
		var failure *apierr.Error
		if states != nil || !errors.As(err, &failure) || failure.Code != apierr.ProtocolError {
			t.Fatalf("invalid legacy award states=%+v err=%v want apierr.ProtocolError", states, err)
		}
		if reservationRefused(err) {
			t.Fatalf("invalid legacy award unexpectedly treated as node-local refusal: %v", err)
		}
	})

	t.Run("prepare_rejects_unsolicited_compact_activations", func(t *testing.T) {
		control, err := NewControllerControl(launcherWireFake{
			sync: func(context.Context, controllerwire.LauncherSyncRequest) (controllerwire.LauncherSyncResponse, error) {
				return controllerwire.LauncherSyncResponse{
					ActivatedV1: []controllerwire.LauncherActivatedWorkV1{},
					Prepared:    []controllerwire.LauncherPreparation{{LeaseRef: baseBinding.LeaseRef(), ExpiresAt: leaseExpiry}},
				}, nil
			},
		}, controllerwire.ClaimRequest{RunnerVersion: "v1", Kinds: []capability.UnitKind{capability.UnitNode}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = control.Prepare(t.Context(), []capability.LeaseRef{baseBinding.LeaseRef()})
		var failure *apierr.Error
		if !errors.As(err, &failure) || failure.Code != apierr.ProtocolError {
			t.Fatalf("Prepare err=%v want apierr.ProtocolError", err)
		}
	})
}

func TestRunQuarantinesOrphanOnJoinedAwardMismatchAndKeepsClaiming(t *testing.T) {
	for _, mode := range []string{"changed_legacy_binding", "foreign_deferred_fence"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l, kube, boundary, baseControl := fixture()
				tamperedUnit := wireAward(capability.UnitNode)
				tamperedUnit.Capability = ""
				tamperedUnit.UnitID = "tampered"
				tamperedUnit.Request.Request.Team = "hostile"
				tamperedUnit.Accepted.Spec.Request.Request.Team = "hostile"
				tampered, err := cloudBinding(tamperedUnit, capability.DeliveryBootstrap)
				if err != nil {
					t.Fatal(err)
				}
				healthy := boundaryBinding("team")
				healthy.UnitID = "healthy"

				for _, node := range []*corev1.Node{reservedNode(t, "tampered", tampered, ""), reservedNode(t, "healthy", healthy, "")} {
					if _, err := kube.CoreV1().Nodes().Create(t.Context(), node, metav1.CreateOptions{}); err != nil {
						t.Fatal(err)
					}
				}

				syncControl, err := NewControllerControl(launcherWireFake{
					claim: func(context.Context, controllerwire.ClaimRequest) (controllerwire.ClaimResponse, error) {
						return controllerwire.ClaimResponse{}, nil
					},
					sync: func(_ context.Context, req controllerwire.LauncherSyncRequest) (controllerwire.LauncherSyncResponse, error) {
						if len(req.Observed) == 1 && req.Observed[0].Award == tampered.LeaseRef() {
							if mode == "changed_legacy_binding" {
								drifted := tamperedUnit
								drifted.Request.Request.Team = "other-team"
								accepted := *tamperedUnit.Accepted
								accepted.Spec.Request.Request.Team = "other-team"
								drifted.Accepted = &accepted
								return controllerwire.LauncherSyncResponse{Awards: []controllerwire.ClaimedUnit{drifted}, Retired: []capability.LeaseRef{}}, nil
							}
							foreign := tampered.LeaseRef()
							foreign.Generation++
							return controllerwire.LauncherSyncResponse{Awards: []controllerwire.ClaimedUnit{}, Deferred: []capability.LeaseRef{foreign}, Retired: []capability.LeaseRef{}}, nil
						}
						return controllerwire.LauncherSyncResponse{Awards: []controllerwire.ClaimedUnit{}, Retired: []capability.LeaseRef{req.Observed[0].Award}}, nil
					},
				}, controllerwire.ClaimRequest{RunnerVersion: "v1", Kinds: []capability.UnitKind{capability.UnitNode}})
				if err != nil {
					t.Fatal(err)
				}

				claimed := make(chan struct{})
				l.Poll = time.Second
				l.Control = claimSignalControl{
					CloudControl: publicationControl{
						CloudControl: baseControl,
						sync: func(observed []CloudJobObservation) ([]CloudJobState, error) {
							return syncControl.Sync(t.Context(), observed)
						},
					},
					claimed: claimed,
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- l.Run(ctx) }()
				synctest.Wait()
				reached := false
				select {
				case <-claimed:
					reached = true
				default:
				}
				cancel()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				node, err := kube.CoreV1().Nodes().Get(t.Context(), "tampered", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if !reached {
					t.Fatal("joined award mismatch stopped claims for other teams")
				}
				if !node.Spec.Unschedulable || node.Annotations[quarantineAnnotation] == "" || !slices.ContainsFunc(node.Spec.Taints, func(t corev1.Taint) bool { return t.Key == quarantineAnnotation }) {
					t.Fatalf("tampered node was not quarantined: unschedulable=%v annotations=%v taints=%v", node.Spec.Unschedulable, node.Annotations, node.Spec.Taints)
				}
				if boundary.releases != 1 {
					t.Fatalf("healthy orphaned reservation releases = %d want 1", boundary.releases)
				}
			})
		})
	}
}
