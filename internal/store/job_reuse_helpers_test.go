package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

const (
	provenRepo = runspec.RepoKey("gh:1")
	provenSHA  = "89abcdef0123456789abcdef0123456789abcdef"
	provenJob  = "record"
)

type provenSeed struct {
	repo    runspec.RepoKey
	sha     string
	proof   func(t *testing.T) runspec.Provenance
	options runspec.Options
	env     []string
}

func appProof(id int64, sha string, defaultBranch bool) func(t *testing.T) runspec.Provenance {
	return func(t *testing.T) runspec.Provenance {
		ref := "refs/heads/agent"
		if defaultBranch {
			ref = "refs/heads/main"
		}
		p, err := runspec.AppProvenance(runspec.AppFacts{
			Repository: "acme/repo", Event: "push", RepositoryID: id, DeliveryKey: fmt.Sprintf("delivery-%d-%s-%v", id, sha[:8], defaultBranch),
			VerifiedAt: time.Unix(1700000000, 0), Ref: ref, SHA: sha, DefaultBranch: "main", DefaultBranchPush: defaultBranch,
		}, runspec.Optional[runspec.PullRequest]{}, "gate")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
}

func provenTenant(t *testing.T, st *store.Store, team store.Team) *store.Tenant {
	t.Helper()
	if err := st.AsOperator().TestOnlyCreateTeam(t.Context(), team); err != nil {
		t.Fatal(err)
	}
	tenant, err := st.ForTeam(t.Context(), team)
	if err != nil {
		t.Fatal(err)
	}
	return tenant
}

func seedProven(t *testing.T, tenant *store.Tenant, id, pipeline string, seed provenSeed, finished time.Time) {
	t.Helper()
	if err := tenant.TestOnlySeedSealedRun(t.Context(), id, pipeline, seed.repo, seed.sha, seed.proof(t), seed.options, finished, seed.env...); err != nil {
		t.Fatal(err)
	}
	if err := tenant.TestOnlySeedNode(t.Context(), id, provenJob, "success", true); err != nil {
		t.Fatal(err)
	}
}
