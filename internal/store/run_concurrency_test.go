package store_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func fifoFixture(t *testing.T, db *store.Store) (*store.Tenant, store.IntakeRequest) {
	t.Helper()
	var req store.IntakeRequest
	tenant, _, err := storePlanSealRequestWith(t.Context(), db, func(r *store.IntakeRequest, _ *nodewire.PlanDoc) {
		r.Request.Git.Ref = "topic"
		req = *r
	})
	if err != nil {
		t.Fatal(err)
	}
	return tenant, req
}

func TestConcurrentRunLimitEvictsInAdmissionOrder(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		tenant, base := fifoFixture(t, target.Open(t, store.WithPolicies(sealStorePolicies)))
		submit := func(key, pipeline, ref string, limit int) store.AdmissionResult {
			t.Helper()
			req := base
			req.Request.Pipeline, req.Request.Git.Ref, req.IdempotencyKey = pipeline, ref, key
			req.Request.RequestedArgs = map[string]string{"input": key}
			if limit > 0 {
				req.Request.Concurrency = &runspec.RunConcurrency{Repository: req.Request.Git.Repository.Key, Ref: ref, MaxActiveRuns: limit, Eviction: "fifo"}
			}
			admitted, err := tenant.AdmitRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			return admitted
		}
		check := func(r store.AdmissionResult, evicted bool) {
			t.Helper()
			row, err := tenant.ReadRun(t.Context(), r.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if (row.CancelRequestedAt != nil) != evicted {
				t.Errorf("run %s evicted = %t, want %t", r.RunID, row.CancelRequestedAt != nil, evicted)
			}
		}
		pinned := submit("independent", "ci", "topic", 0)
		otherRef := submit("other-ref", "ci", "other", 1)
		otherPipeline := submit("other-pipeline", "lint", "topic", 1)
		a := submit("first", "ci", "topic", 2)
		b := submit("second", "ci", "topic", 2)
		check(a, false)
		c := submit("third", "ci", "topic", 2)
		check(a, true)
		check(b, false)
		check(c, false)
		replayed := submit("first", "ci", "topic", 2)
		if !replayed.Replayed || replayed.RunID != a.RunID {
			t.Fatal("earlier keyed submission was not replayed")
		}
		check(b, false)
		failed := base
		failed.Request.Pipeline = "ci"
		failed.IdempotencyKey = "failed"
		failed.Request.Concurrency = &runspec.RunConcurrency{Repository: base.Request.Git.Repository.Key, Ref: "topic", MaxActiveRuns: 1, Eviction: "fifo"}
		failed.LocalSecrets = map[string]string{"undeclared": "input"}
		if _, err := tenant.AdmitRun(t.Context(), failed); err == nil {
			t.Fatal("expected undeclared secret refusal")
		}
		check(b, false)
		check(c, false)
		for _, change := range []func(*runspec.Source){
			func(s *runspec.Source) { s.WorkingTree = true },
			func(s *runspec.Source) { s.Location.LocalCheckout = t.TempDir() },
			func(s *runspec.Source) { s.BundleDigest = runspec.Optional[string]{Set: true, Value: "uploaded"} },
		} {
			unpublished := failed
			unpublished.LocalSecrets = nil
			change(&unpublished.Request.Source)
			if _, err := tenant.AdmitRun(t.Context(), unpublished); err == nil {
				t.Fatal("unpublished source replaced a branch run")
			}
			check(b, false)
			check(c, false)
		}
		d := submit("lower-limit", "ci", "topic", 1)
		check(b, true)
		check(c, true)
		check(d, false)
		check(pinned, false)
		check(otherRef, false)
		check(otherPipeline, false)

		const submissions = 6
		ready := make(chan struct{})
		results := make([]store.AdmissionResult, submissions)
		errs := make([]error, submissions)
		var workers sync.WaitGroup
		for i := range results {
			workers.Go(func() {
				r := base
				r.Request.Pipeline = "ci"
				r.IdempotencyKey = fmt.Sprintf("racing-%d", i)
				r.Request.Concurrency = &runspec.RunConcurrency{Repository: r.Request.Git.Repository.Key, Ref: "topic", MaxActiveRuns: 2, Eviction: "fifo"}
				<-ready
				results[i], errs[i] = tenant.AdmitRun(t.Context(), r)
			})
		}
		close(ready)
		workers.Wait()
		var newest int64
		for i, r := range results {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			newest = max(newest, r.Number)
		}
		for _, r := range results {
			check(r, r.Number < newest-1)
		}
		check(d, true)
	})
}
