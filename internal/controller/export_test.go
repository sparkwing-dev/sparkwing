package controller

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"

	"github.com/sparkwing-dev/sparkwing/internal/store"

	"golang.org/x/crypto/ssh"
)

var (
	EngineAcceptedFixturePlan = func(t *testing.T, st *store.Store, team store.Team, runID string, jobs ...string) {
		engineAcceptedFixturePlan(t, &engineFixture{Store: st}, team, runID, jobs...)
	}
	EngineClaimHTTPFixture = engineClaimHTTPFixture
	EngineClaimHTTP        = engineClaimHTTP
	EngineAdmitBearer      = engineAdmitBearer
	ChildIntakeFixture     = childIntakeFixture
	EngineSQL              = engineSQL
	EngineHTTPRoot         = engineHTTPRoot
	AssertedProvenance     = assertedProvenance
	SealWith               = sealWith
)

// OperatorHealth reads the report the operator health route serves, without
// the route's authorization.
func OperatorHealth(t *testing.T, s *Server) controllerwire.OperatorHealth {
	t.Helper()
	w := httptest.NewRecorder()
	if err := s.handleOperatorHealth(w, httptest.NewRequest(http.MethodGet, "/api/v1/operator/health", nil), capability.Authorized{}); err != nil {
		t.Fatal(err)
	}
	var out controllerwire.OperatorHealth
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// SetHostKeyScan replaces the ssh host key read a new git credential makes,
// so a test serves a key without dialing a host.
func SetHostKeyScan(s *Server, scan func(ctx context.Context, host string, port int) (ssh.PublicKey, error)) {
	s.hostKeyScan = scan
}

// SetSourceLookup replaces the clone host resolver intake source selection
// uses, so a test reaches fixture remotes without real DNS.
func SetSourceLookup(s *Server, lookup sourceurl.Lookup) {
	s.sourceLookup = lookup
}

// FixtureCloneHostLookup resolves every clone host to one public address.
func FixtureCloneHostLookup(ctx context.Context, host string) ([]net.IPAddr, error) {
	return fixtureCloneHostLookup(ctx, host)
}

// BindTenantPortForTest binds one fake tenant rather than independent route ports.
func BindTenantPortForTest[P any](s *Server, resolve func(context.Context, store.Team) (P, error)) *Server {
	return testOnlyTenantPort(s, resolve)
}

// ProcessGitHubInboxForTest drains due deliveries through the production lease worker.
func ProcessGitHubInboxForTest(s *Server, ctx context.Context) (map[string]struct {
	Status int
	Body   []byte
}, error,
) {
	results := make(map[string]struct {
		Status int
		Body   []byte
	})
	for {
		out, err := s.processNextGitHubDelivery(ctx)
		if err != nil || out == nil {
			return results, err
		}
		results[out.digest] = struct {
			Status int
			Body   []byte
		}{out.status, append([]byte(nil), out.body.Bytes()...)}
	}
}

// WithCostRate sets the USD-per-runner-hour rate the receipt builder
// uses to compute compute_cents. source is echoed into the
// receipt's rate_source field for provenance. Zero rate = receipts
// report compute_cents:0, matching unconfigured-profile semantics.
func (s *Server) WithCostRate(rate float64, source string) *Server {
	s.costPerRunnerHour = rate
	s.costRateSource = source
	return s
}

// VerifiedIntakeContextForTest supplies the source identity resolved before HTTP intake.
func VerifiedIntakeContextForTest(ctx context.Context, request runspec.Request) context.Context {
	return context.WithValue(ctx, verifiedIntakeSourceKey{}, verifiedIntakeSource{location: request.Source.Location, repository: request.Git.Repository})
}

type SyncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *SyncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *SyncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// IdleSince sets every team's idle poll clock to at.
func IdleSince(s *Server, at time.Time) { s.recordQueueActivity(at) }

// ResetQueueActivity sets every idle poll clock to at and forgets every team's own clock.
func ResetQueueActivity(s *Server, at time.Time) {
	s.queueActivity.mu.Lock()
	defer s.queueActivity.mu.Unlock()
	s.queueActivity.all, s.queueActivity.any, s.queueActivity.teams = at.UnixNano(), at.UnixNano(), nil
}

// TeamIdleSince sets one team's idle poll clock to at, even when it is older than the clock's reading.
func TeamIdleSince(s *Server, team store.Team, at time.Time) {
	s.queueActivity.mu.Lock()
	defer s.queueActivity.mu.Unlock()
	if s.queueActivity.teams == nil {
		s.queueActivity.teams = map[store.Team]int64{}
	}
	s.queueActivity.teams[team] = at.UnixNano()
}

// ClaimPollAdvice is the idle interval s would advise a claimant of team now.
func ClaimPollAdvice(s *Server, team store.Team) time.Duration {
	return s.claimPollAdvice(team, time.Now())
}

// SetRetirementClockForTest replaces the clock that times run retirement's drain budget.
func (s *Server) SetRetirementClockForTest(clock func() time.Time) { s.retirementClock = clock }

// MarkRunDuringDetailReadForTest makes the server's engine run mark, as retention would, before it reads that run's
// detail, so a test can land a retention mark inside one request.
func (s *Server) MarkRunDuringDetailReadForTest(mark func(ctx context.Context, team store.Team, run string)) {
	engine := s.engineController
	engine.ReadRunStatus = func(ctx context.Context, team store.Team, run string) (RunStatusFacts, error) {
		mark(ctx, team, run)
		return engine.readStoredRunStatus(ctx, team, run)
	}
}
