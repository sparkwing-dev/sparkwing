package client

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestFailedRequestsSayWhichRequestAndWhy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		want     string
		wantCode apierr.Code
	}{
		{"retryable without Retry-After", http.StatusServiceUnavailable, `{"error":{"code":"unavailable","message":"restarting"}}`, "POST /api/v1/claims/c1/heartbeat: restarting", hosterr.Unavailable},
		{"malformed refusal", http.StatusBadRequest, `{"error":}`, "malformed controller response at byte 10", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := testEngine(t, func(*http.Request) (*http.Response, error) {
				calls++
				return engineResponse(tc.status, tc.body), nil
			})
			_, err := c.Renew(t.Context(), "c1", controllerwire.RenewalRequest{})
			if err == nil || calls != 1 {
				t.Fatalf("err = %v after %d calls, want one refused call", err, calls)
			}
			if !strings.HasSuffix(err.Error(), tc.want) {
				t.Errorf("error %q does not end with %q", err, tc.want)
			}
			var code apierr.Code
			if failure := (*apierr.Error)(nil); errors.As(err, &failure) {
				code = failure.Code
			}
			if code != tc.wantCode {
				t.Errorf("error %v has code %q, want %q", err, code, tc.wantCode)
			}
		})
	}
}

func TestSelectorRefusalShowsTheRefusedValue(t *testing.T) {
	c := testEngine(t, func(*http.Request) (*http.Response, error) {
		t.Error("an invalid selector reached the controller")
		return nil, errors.New("unreachable")
	})
	for _, tc := range []struct {
		name string
		call func() error
		want string
	}{
		{"run", func() error { _, err := c.ReadRun(t.Context(), ".."); return err }, `invalid run selector ".."`},
		{"job", func() error {
			_, err := c.TransitionJob(t.Context(), "run", "build\n", controllerwire.JobTransitionRequest{})
			return err
		}, `invalid job selector "build\n"`},
		{"claim", func() error {
			_, err := c.Renew(t.Context(), "", controllerwire.RenewalRequest{})
			return err
		}, `invalid claim selector ""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			var failure *apierr.Error
			if !errors.As(err, &failure) || failure.Code != apierr.BadRequest || failure.Message != tc.want {
				t.Errorf("refusal = %v, want %s", err, tc.want)
			}
		})
	}
}
