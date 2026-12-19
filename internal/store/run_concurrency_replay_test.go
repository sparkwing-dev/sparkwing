package store

import (
	"errors"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestRunLimitReplayUsesCurrentRepositoryAccess(t *testing.T) {
	tenant, input, _ := intakeFixture(t)
	input.Request.Git.Repository.Display = "acme/app"
	input.Request.Concurrency = &runspec.RunConcurrency{Repository: input.Request.Git.Repository.Key, Ref: input.Request.Git.Ref, MaxActiveRuns: 1, Eviction: "fifo"}
	input.IdempotencyKey = "first"
	query := func(name, scope string, control bool) IntakeRequest {
		credential := authorityRoot(name, string(tenant.team))
		credential.Subject = authorityRoot("member", string(tenant.team)).Subject
		credential.Grants = []capability.Grant{capability.RunsWrite}
		if control {
			credential.Grants = append(credential.Grants, capability.RunsControl)
		}
		credential.Repositories = []string{scope}
		authorityPersist(t, tenant.s, credential)
		req := input
		req.Authority = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: credential.Prefix}
		return req
	}
	scoped := query("scoped", "github.com/acme/*", true)
	first, err := tenant.AdmitRun(t.Context(), scoped)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, scope      string
		control, allowed bool
	}{
		{"same-repo", "gh:1", true, true},
		{"same-org", "github.com/acme/*", true, true},
		{"write-only", "gh:1", false, false},
		{"other-repo", "gh:2", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := query(tc.name, tc.scope, tc.control)
			replay, found, err := tenant.ReplayRun(t.Context(), req)
			var refusal *ErrIllegalTransition
			if tc.allowed {
				if err != nil || !found || replay.RunID != first.RunID {
					t.Fatalf("replay=%+v, found=%t, err=%v", replay, found, err)
				}
			} else if !errors.As(err, &refusal) || refusal.Reason != ReasonHolderRights {
				t.Fatalf("expected holder refusal, got %v", err)
			}
		})
	}
}
