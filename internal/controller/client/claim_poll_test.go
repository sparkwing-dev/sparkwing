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
