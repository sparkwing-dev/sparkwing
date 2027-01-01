package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

// TestJobReuseProofIsNotGivenByARunStartedWithArguments states that a reference to a proven run
// at the reader's commit names a pipeline and a job and no arguments, so a run someone started
// with arguments may have judged something else and is sealed as unable to prove the commit.
func TestJobReuseProofIsNotGivenByARunStartedWithArguments(t *testing.T) {
	plain := runspec.Request{Pipeline: "gate"}
	if !plain.ProofEligible() {
		t.Fatal("a run started with no arguments and no options cannot prove its commit")
	}
	// bug: on main a run started with arguments is sealed as proof eligible.
	narrowed := runspec.Request{Pipeline: "gate", RequestedArgs: map[string]string{"scope": "docs"}}
	if narrowed.ProofEligible() {
		t.Fatal("a run started with --scope docs is sealed as able to prove its commit, though the reader asked for the pipeline without arguments")
	}
}

// TestJobReuseProofIsNotGivenByAResultReusedFromARunThatCouldNotProve states that a reused
// result proves no more than the run that executed it: a clean proven run whose job only reused
// the result of a run that sealed an environment variable does not prove the commit.
func TestJobReuseProofIsNotGivenByAResultReusedFromARunThatCouldNotProve(t *testing.T) {
	st := storetest.Open(t)
	tenant := provenTenant(t, st, "a")
	now := time.Unix(1700000000, 0)
	clean := provenSeed{repo: provenRepo, sha: provenSHA, proof: appProof(1, provenSHA, false)}
	executed := clean
	executed.env = []string{"GOFLAGS"}
	seedProven(t, tenant, "executed", "gate", executed, now.Add(-2*time.Minute))
	if err := tenant.TestOnlySeedSealedRun(t.Context(), "reused", "gate", clean.repo, clean.sha, clean.proof(t), clean.options, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := tenant.TestOnlySeedNode(t.Context(), "reused", provenJob, "memoized", true); err != nil {
		t.Fatal(err)
	}
	seedProven(t, tenant, "reader", "main-ci", provenSeed{repo: provenRepo, sha: provenSHA, proof: appProof(1, provenSHA, true)}, now)
	// bug: on main the run that only reused the result answers the reader.
	got, err := tenant.GetLatestProvenRunAtCommit(t.Context(), "gate", provenJob, "reader", []string{"success"}, 0)
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the only run that executed the job sealed GOFLAGS, yet run %q, which reused its result, proved the commit: %v", got.ID, err)
	}
}
