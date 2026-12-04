package client

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestLauncherSyncCompactHeaderAndUnchangedRequestBody(t *testing.T) {
	fence := capability.LeaseRef{Kind: capability.UnitNode, ID: "unit-1", Holder: "launcher", Generation: 2}
	for _, compact := range []bool{false, true} {
		name := "legacy"
		if compact {
			name = "compact"
		}
		t.Run(name, func(t *testing.T) {
			var gotHeaders []string
			var rawBody []byte
			c := testEngine(t, func(req *http.Request) (*http.Response, error) {
				gotHeaders = append([]string(nil), req.Header.Values(controllerwire.LauncherSyncResponseFormatHeader)...)
				var err error
				rawBody, err = io.ReadAll(req.Body)
				if err != nil {
					t.Fatal(err)
				}
				return engineResponse(200, `{"awards":[],"retired":[]}`), nil
			})
			_, err := c.SyncLauncher(t.Context(), controllerwire.LauncherSyncRequest{
				Observed:           []capability.LauncherObservation{{Award: fence}},
				Activations:        []capability.LauncherActivation{{Award: fence, NodeUID: "node-1", ReservationID: "res-1"}},
				CompactActivations: compact,
			})
			if err != nil {
				t.Fatal(err)
			}
			if compact {
				if len(gotHeaders) != 1 || gotHeaders[0] != controllerwire.LauncherSyncActivationCompactV1 {
					t.Fatalf("compact header=%v want [%q]", gotHeaders, controllerwire.LauncherSyncActivationCompactV1)
				}
			} else if len(gotHeaders) != 0 {
				t.Fatalf("legacy request sent format header=%v", gotHeaders)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(rawBody, &keys); err != nil {
				t.Fatal(err)
			}
			if _, ok := keys["compact_activations"]; ok {
				t.Fatalf("request JSON unexpectedly included compact_activations: %s", string(rawBody))
			}
		})
	}
}

func TestLauncherSyncCompactClosedRecordAndProtocolErrors(t *testing.T) {
	fence := capability.LeaseRef{Kind: capability.UnitNode, ID: "unit-1", Holder: "launcher", Generation: 2}
	otherFence := capability.LeaseRef{Kind: capability.UnitNode, ID: "unit-2", Holder: "launcher", Generation: 3}
	validReq := controllerwire.LauncherSyncRequest{
		Observed:           []capability.LauncherObservation{{Award: fence}},
		Activations:        []capability.LauncherActivation{{Award: fence, NodeUID: "node-1", ReservationID: "res-1"}},
		CompactActivations: true,
	}

	validItem := func() map[string]any {
		return map[string]any{
			"award": map[string]any{
				"kind":       "node",
				"id":         "unit-1",
				"holder":     "launcher",
				"generation": 2,
			},
			"team":             "team-a",
			"run_id":           "run-1",
			"job_id":           "job-1",
			"attempt":          0,
			"lease_expires_at": time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC).Format(time.RFC3339Nano),
			"cloud_resources": map[string]any{
				"cores":        2.0,
				"memory_bytes": int64(4 << 30),
			},
		}
	}

	marshalResp := func(t *testing.T, payload any) string {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	t.Run("attempt_zero_succeeds", func(t *testing.T) {
		calls := 0
		body := marshalResp(t, map[string]any{
			"awards":       []any{},
			"retired":      []any{},
			"activated_v1": []any{validItem()},
		})
		c := testEngine(t, func(*http.Request) (*http.Response, error) {
			calls++
			return engineResponse(200, body), nil
		})
		res, err := c.SyncLauncher(t.Context(), validReq)
		if err != nil || calls != 1 || len(res.ActivatedV1) != 1 || res.ActivatedV1[0].Attempt != 0 || res.ActivatedV1[0].CloudResources != (match.Resources{Cores: 2, MemoryBytes: 4 << 30}) {
			t.Fatalf("attempt zero sync: res=%+v calls=%d err=%v", res, calls, err)
		}
	})

	rejectCases := []struct {
		name string
		req  controllerwire.LauncherSyncRequest
		body func(*testing.T) string
	}{
		{
			name: "missing_attempt",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				delete(item, "attempt")
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "null_attempt",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["attempt"] = nil
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "negative_attempt",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["attempt"] = -1
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "missing_lease_expires_at",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				delete(item, "lease_expires_at")
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "null_lease_expires_at",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["lease_expires_at"] = nil
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "zero_lease_expires_at",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["lease_expires_at"] = "0001-01-01T00:00:00Z"
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "zero_cores",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["cloud_resources"] = map[string]any{"cores": 0.0, "memory_bytes": int64(4 << 30)}
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "negative_cores",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["cloud_resources"] = map[string]any{"cores": -2.0, "memory_bytes": int64(4 << 30)}
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "zero_memory",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["cloud_resources"] = map[string]any{"cores": 2.0, "memory_bytes": 0}
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "negative_memory",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["cloud_resources"] = map[string]any{"cores": 2.0, "memory_bytes": -1}
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "extra_capability_field",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["capability"] = "swk_secret"
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "extra_engine_field",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["engine"] = map[string]any{"version": "v1"}
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "extra_spec_field",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["spec"] = map[string]any{}
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "extra_upsize_field",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["cloud_upsize_enabled"] = true
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "extra_nested_award_field",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["award"].(map[string]any)["extra"] = "bad"
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "extra_nested_resources_field",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				item["cloud_resources"].(map[string]any)["extra"] = 1
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "case_folded_attempt_field",
			req:  validReq,
			body: func(t *testing.T) string {
				item := validItem()
				delete(item, "attempt")
				item["Attempt"] = 0
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{item}})
			},
		},
		{
			name: "duplicate_attempt_field",
			req:  validReq,
			body: func(*testing.T) string {
				return `{"awards":[],"retired":[],"activated_v1":[{"award":{"kind":"node","id":"unit-1","holder":"launcher","generation":2},"team":"team-a","run_id":"run-1","job_id":"job-1","attempt":0,"attempt":1,"lease_expires_at":"2030-01-02T03:04:05Z","cloud_resources":{"cores":2,"memory_bytes":4294967296}}]}`
			},
		},
		{
			name: "null_activated_v1",
			req:  validReq,
			body: func(*testing.T) string {
				return `{"awards":[],"retired":[],"activated_v1":null}`
			},
		},
		{
			name: "null_element_in_activated_v1",
			req:  validReq,
			body: func(*testing.T) string {
				return `{"awards":[],"retired":[],"activated_v1":[null]}`
			},
		},
		{
			name: "unsolicited_compact_item",
			req: controllerwire.LauncherSyncRequest{
				Observed:           []capability.LauncherObservation{{Award: fence}},
				Activations:        []capability.LauncherActivation{{Award: fence, NodeUID: "node-1", ReservationID: "res-1"}},
				CompactActivations: false,
			},
			body: func(t *testing.T) string {
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{validItem()}})
			},
		},
		{
			name: "unsolicited_empty_activated_v1",
			req: controllerwire.LauncherSyncRequest{
				Observed:           []capability.LauncherObservation{{Award: fence}},
				CompactActivations: false,
			},
			body: func(*testing.T) string {
				return `{"awards":[],"retired":[],"activated_v1":[]}`
			},
		},
		{
			name: "compact_item_on_unactivated_observation",
			req: controllerwire.LauncherSyncRequest{
				Observed:           []capability.LauncherObservation{{Award: fence}, {Award: otherFence}},
				Activations:        []capability.LauncherActivation{{Award: otherFence, NodeUID: "node-2", ReservationID: "res-2"}},
				CompactActivations: true,
			},
			body: func(t *testing.T) string {
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{validItem()}})
			},
		},
		{
			name: "duplicate_compact_item",
			req:  validReq,
			body: func(t *testing.T) string {
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "activated_v1": []any{validItem(), validItem()}})
			},
		},
		{
			name: "contradictory_compact_and_legacy_award",
			req:  validReq,
			body: func(t *testing.T) string {
				legacy := controllerwire.ClaimedUnit{
					Unit:    capability.UnitNode,
					UnitID:  fence.ID,
					Binding: capability.Binding{Kind: capability.BindingNode, Holder: fence.Holder, Generation: fence.Generation},
				}
				return marshalResp(t, map[string]any{"awards": []any{legacy}, "retired": []any{}, "activated_v1": []any{validItem()}})
			},
		},
		{
			name: "contradictory_compact_and_deferred",
			req:  validReq,
			body: func(t *testing.T) string {
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{}, "deferred": []any{fence}, "activated_v1": []any{validItem()}})
			},
		},
		{
			name: "contradictory_compact_and_retired",
			req:  validReq,
			body: func(t *testing.T) string {
				return marshalResp(t, map[string]any{"awards": []any{}, "retired": []any{fence}, "activated_v1": []any{validItem()}})
			},
		},
		{
			name: "successful_response_with_error_member",
			req:  validReq,
			body: func(*testing.T) string {
				return `{"awards":[],"retired":[],"error":{"code":"internal","message":"bad"}}`
			},
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			payload := tc.body(t)
			c := testEngine(t, func(*http.Request) (*http.Response, error) {
				calls++
				return engineResponse(200, payload), nil
			})
			res, err := c.SyncLauncher(t.Context(), tc.req)
			if calls != 1 {
				t.Fatalf("calls=%d want 1 (no post-response retry)", calls)
			}
			var failure *apierr.Error
			if !errors.As(err, &failure) || failure.Code != apierr.ProtocolError {
				t.Fatalf("err=%v want apierr.ProtocolError", err)
			}
			if len(res.ActivatedV1) != 0 || len(res.Awards) != 0 || len(res.Retired) != 0 || len(res.Deferred) != 0 {
				t.Fatalf("failed sync returned partial state: %+v", res)
			}
		})
	}
}

func TestLauncherSyncActivationSuppressesGenericRetryWhileNonActivationRetries(t *testing.T) {
	fence := capability.LeaseRef{Kind: capability.UnitNode, ID: "unit-1", Holder: "launcher", Generation: 2}
	activationReq := controllerwire.LauncherSyncRequest{
		Observed:           []capability.LauncherObservation{{Award: fence}},
		Activations:        []capability.LauncherActivation{{Award: fence, NodeUID: "node-1", ReservationID: "res-1"}},
		CompactActivations: true,
	}

	noRetryCases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "malformed_503_with_retry_after", status: http.StatusServiceUnavailable, body: "<html>bad gateway</html>"},
		{name: "unavailable_503_with_retry_after", status: http.StatusServiceUnavailable, body: `{"error":{"code":"unavailable","message":"overloaded"}}`},
		{name: "rate_limited_429_with_retry_after", status: http.StatusTooManyRequests, body: `{"error":{"code":"rate_limited","message":"slow down"}}`},
	}

	for _, tc := range noRetryCases {
		t.Run("activation_"+tc.name, func(t *testing.T) {
			calls := 0
			c := testEngine(t, func(*http.Request) (*http.Response, error) {
				calls++
				resp := engineResponse(tc.status, tc.body)
				resp.Header.Set("Retry-After", "0")
				return resp, nil
			})
			_, err := c.SyncLauncher(t.Context(), activationReq)
			if err == nil {
				t.Fatal("expected activation sync error")
			}
			if calls != 1 {
				t.Fatalf("activation sync retried: calls=%d want 1 (err=%v)", calls, err)
			}
		})
	}

	t.Run("non_activation_preserves_malformed_503_retry", func(t *testing.T) {
		calls := 0
		c := testEngine(t, func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				resp := engineResponse(http.StatusServiceUnavailable, "<html>bad gateway</html>")
				resp.Header.Set("Retry-After", "0")
				return resp, nil
			}
			return engineResponse(http.StatusOK, `{"awards":[],"retired":[]}`), nil
		})
		_, err := c.SyncLauncher(t.Context(), controllerwire.LauncherSyncRequest{
			Observed: []capability.LauncherObservation{{Award: fence}},
		})
		if err != nil {
			t.Fatalf("non-activation sync did not recover on retry: %v", err)
		}
		if calls != 2 {
			t.Fatalf("non-activation sync calls=%d want 2", calls)
		}
	})
}
