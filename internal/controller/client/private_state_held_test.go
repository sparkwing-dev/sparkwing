package client

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestHeldSnapshotReadSendsItsConditionAndReadsNotModified(t *testing.T) {
	encoded, err := json.Marshal(runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{ID: "run", StateSeq: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	changed := string(encoded)
	for _, test := range []struct {
		name     string
		status   int
		etag     string
		body     string
		modified bool
		version  string
	}{
		{"unchanged", http.StatusNotModified, `W/"v1"`, "", false, "v1"},
		{"changed", http.StatusOK, `W/"v2"`, changed, true, "v2"},
		{"controller ignores the condition", http.StatusOK, "", changed, true, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := restartStateClient(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/api/v1/runs/run/local-host/snapshot" || r.Header.Get("If-None-Match") != `W/"v1"` || r.Header.Get(localhostwire.SnapshotWaitHeader) != "25000" {
					t.Fatalf("held read sent %s %v", r.URL.Path, r.Header)
				}
				response := engineResponse(test.status, test.body)
				if test.etag != "" {
					response.Header.Set("ETag", test.etag)
				}
				return response, nil
			})
			snapshot, version, modified, err := c.WaitSnapshot(t.Context(), "run", "v1", localhostwire.MaxSnapshotWait)
			if err != nil || modified != test.modified || version != test.version || modified && snapshot.Run.StateSeq != 3 {
				t.Fatalf("held read = run %q seq %d, version %q, modified %v: %v", snapshot.Run.ID, snapshot.Run.StateSeq, version, modified, err)
			}
		})
	}
}

func TestHeldSnapshotReadOutlastsTheClientTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := NewLocalHostClient(EngineOptions{URL: "http://controller", HTTP: &http.Client{Timeout: 50 * time.Millisecond, Transport: engineTransport(func(r *http.Request) (*http.Response, error) {
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(150 * time.Millisecond):
			}
			response := engineResponse(http.StatusNotModified, "")
			response.Header.Set("ETag", `"v1"`)
			return response, nil
		})}, Bearer: func(context.Context) (string, error) { return "owner-award", nil }}, "run")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, _, modified, err := c.WaitSnapshot(t.Context(), "run", "v1", 200*time.Millisecond); err != nil || modified {
			t.Fatalf("held read inside its extended timeout: %v %v", modified, err)
		}
	})
}

func TestHeldSnapshotReadRefusesAnotherRunOrNoCondition(t *testing.T) {
	c := restartStateClient(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("refused held read reached the controller")
		return nil, nil
	})
	for _, read := range []struct {
		run, after string
		wait       time.Duration
	}{{"other", "v1", time.Second}, {"run", "", time.Second}, {"run", "v1", 0}} {
		if _, _, _, err := c.WaitSnapshot(t.Context(), read.run, read.after, read.wait); err == nil {
			t.Fatalf("held read %+v was sent", read)
		}
	}
}

func TestHeldSnapshotReadKeepsFollowingThroughRateLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, calls := time.Now(), 0
		c := restartStateClient(t, func(*http.Request) (*http.Response, error) {
			calls++
			if time.Since(started) < 2*time.Minute {
				response := engineResponse(http.StatusTooManyRequests, `{"error":{"code":"rate_limited","message":"team request budget exhausted"}}`)
				response.Header.Set("Retry-After", "5")
				return response, nil
			}
			response := engineResponse(http.StatusNotModified, "")
			response.Header.Set("ETag", `W/"v1"`)
			return response, nil
		})
		_, version, modified, err := c.WaitSnapshot(t.Context(), "run", "v1", localhostwire.MaxSnapshotWait)
		if err != nil || modified || version != "v1" {
			t.Fatalf("held read ended under rate limits after %s: %v", time.Since(started), err)
		}
		// hack: each refusal waits at least its five-second advice, so two minutes cost a few dozen requests.
		if calls > 2*60/5+1 {
			t.Fatalf("rate-limited owner sent %d requests in two minutes", calls)
		}
	})
}
