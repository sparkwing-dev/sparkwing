package client

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
)

func TestClaimRetainsIdlePollAdvice(t *testing.T) {
	c := testEngine(t, func(req *http.Request) (*http.Response, error) {
		if got := req.Header.Get(controllerwire.RunnerMaxConcurrentHeader); got != "2" {
			t.Errorf("configured capacity header = %q", got)
		}
		response := engineResponse(http.StatusOK, `{}`)
		response.Header.Set(controllerwire.ClaimPollAfterHeader, "5")
		return response, nil
	})
	result, err := c.Claim(context.Background(), controllerwire.ClaimRequest{MaxConcurrent: 2, Kinds: []capability.UnitKind{capability.UnitNode}})
	if err != nil || result.PollAfter != 5*time.Second {
		t.Fatalf("poll advice = %+v, %v", result, err)
	}
}

func TestClaimNegotiatesCompactSource(t *testing.T) {
	for _, optIn := range []bool{false, true} {
		c := testEngine(t, func(req *http.Request) (*http.Response, error) {
			header := req.Header.Values(controllerwire.ClaimSourceFormatHeader)
			if optIn && (len(header) != 1 || header[0] != controllerwire.ClaimSourceFormatV1) || !optIn && len(header) != 0 {
				t.Errorf("opt-in %t sent header %q", optIn, header)
			}
			return engineResponse(http.StatusOK, `{}`), nil
		})
		if _, err := c.Claim(t.Context(), controllerwire.ClaimRequest{CompactSource: optIn, Kinds: []capability.UnitKind{capability.UnitNode}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCompactExchangeRequestHeader(t *testing.T) {
	body, err := json.Marshal(controllerwire.ExchangeResponse{Claim: controllerwire.ClaimedUnit{RunID: "r1", Capability: "private-exchanged", Unit: capability.UnitNode}})
	if err != nil {
		t.Fatal(err)
	}
	for _, optIn := range []bool{false, true} {
		c := testEngine(t, func(req *http.Request) (*http.Response, error) {
			got := req.Header.Get(controllerwire.CompactExchangeHeader)
			if optIn && got != "v1" || !optIn && got != "" {
				t.Errorf("compact exchange opt-in %t sent %q", optIn, got)
			}
			return engineResponse(http.StatusOK, string(body)), nil
		})
		c.compactExchange = optIn
		if _, err := c.Exchange(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
