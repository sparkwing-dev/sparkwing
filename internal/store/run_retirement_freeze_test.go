package store

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestAMarkedRunRefusesLogWritesAndIsUnavailableToReaders(t *testing.T) {
	s, tenant, actor, attempt := resultFixture(t)
	rewriteSchemaExec(t, s.db, `UPDATE runs SET status='failed',finished_at=? WHERE team='a' AND id='run'`, s.now().UnixNano())
	commit := logCommit(actor, attempt)
	if _, err := tenant.PrepareLogWrite(t.Context(), commit.Subject, actor); err != nil {
		t.Fatalf("log write to an unmarked finished run: %v", err)
	}
	if id, err := tenant.ResolveRunID(t.Context(), "run"); err != nil || id != "run" {
		t.Fatalf("resolve an unmarked run = %q: %v", id, err)
	}
	rewriteSchemaExec(t, s.db, `INSERT INTO run_retirements(team,run_id,reason,marked_at,next_at) VALUES ('a','run','max_age_days',1,1)`)
	var refusal *apierr.Error
	if _, err := tenant.PrepareLogWrite(t.Context(), commit.Subject, actor); !errors.As(err, &refusal) || refusal.Code != apierr.Conflict || !strings.Contains(refusal.Message, "being deleted by retention") {
		t.Fatalf("log write to a marked run = %v, want a retention conflict", err)
	}
	if _, err := tenant.OpenLogSlot(t.Context(), commit.Subject, actor, 7, 3); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "being deleted by retention") {
		t.Fatalf("new log slot for a marked run = %v, want a retention conflict", err)
	}
	if _, err := tenant.ResolveRunID(t.Context(), "run"); !errors.As(err, &refusal) || refusal.Code != apierr.NotFound || !strings.Contains(refusal.Message, "being deleted by retention") {
		t.Fatalf("resolve a marked run = %v, want not found naming retention", err)
	}
	runs, err := tenant.ListRuns(t.Context(), RunFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs {
		if run.ID == "run" {
			t.Fatal("a marked run is still listed")
		}
	}
}

func TestAMarkedRunRefusesNewPublishedUploads(t *testing.T) {
	s, tenant, actor, attempt := resultFixture(t)
	addBlobJob(t, s, blobIntent(actor, attempt), "other")
	publisher := authorityRoot("publisher", "a")
	publisher.Grants = []capability.Grant{capability.DataRead, capability.DataWrite}
	publisher.Binding = capability.Binding{Kind: capability.BindingRun, RunID: attempt.RunID}
	publisher.Data = &capability.DataScope{Use: capability.DataPublish, RepositoryKey: "gh:1", RunID: attempt.RunID, ReadRefs: []string{"manual:"}, WriteRef: "manual:"}
	authorityPersist(t, s, publisher)
	rewriteSchemaExec(t, s.db, "UPDATE runs SET intake_mode='publish',status='success',finished_at=? WHERE team='a' AND id=?", s.now().UnixNano(), attempt.RunID)
	rewriteSchemaExec(t, s.db, "UPDATE node_attempts SET finished_at=?,outcome='success' WHERE team='a' AND run_id=?", s.now().UnixNano(), attempt.RunID)
	selected := runspec.Optional[runspec.AttemptIdentity]{Set: true, Value: attempt}
	intent := func(digest string) blob.UploadIntent {
		return blob.UploadIntent{
			Authority: blob.Authority{CapabilityRef: publisher.Prefix, Attempt: selected},
			Identity:  blob.UploadIdentity{Kind: blob.UploadPublication, Team: "a", RunID: attempt.RunID, Principal: "publisher", CapabilityRef: publisher.Prefix, Attempt: selected},
			Digest:    blob.Digest(strings.Repeat(digest, 64)), Size: 3,
		}
	}
	if _, err := commitTestBlob(t, tenant, intent("a")); err != nil {
		t.Fatalf("publication to an unmarked finished run: %v", err)
	}
	rewriteSchemaExec(t, s.db, `INSERT INTO run_retirements(team,run_id,reason,marked_at,next_at) VALUES ('a',?,'max_age_days',1,1)`, attempt.RunID)
	var refusal *apierr.Error
	if _, err := commitTestBlob(t, tenant, intent("b")); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "being deleted by retention") {
		t.Fatalf("publication to a marked run = %v, want a retention conflict", err)
	}
}

func TestRunListingsLeaveOutRunsRetentionIsDeleting(t *testing.T) {
	s, tenant, _, _ := resultFixture(t)
	now := s.now()
	rewriteSchemaExec(t, s.db, `UPDATE runs SET status='failed',git_branch='main',parent_run_id=NULL,started_at=?,finished_at=? WHERE team='a' AND id='run'`, now.Add(-time.Hour).UnixNano(), now.Add(-time.Hour).UnixNano())
	// safety: retry-1 retries run and retry-2 retries retry-1, so the tree's walk must cross retry-1 to reach retry-2.
	for i, retry := range [][2]string{{"retry-1", "run"}, {"retry-2", "retry-1"}} {
		rewriteSchemaExec(t, s.db, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,started_at,finished_at,log_retention_class,log_retention_days,retry_of,sealed_at,spec_json,spec_hash,plan_json,plan_hash,lineage_json)
SELECT team,?,number+?,pipeline,'failed',request_json,request_hash,request_sealed_at,repo_key,'main',dispatch,intake_mode,created_principal,created_at+?,started_at+?,finished_at+?,log_retention_class,log_retention_days,?,sealed_at,spec_json,spec_hash,plan_json,plan_hash,lineage_json FROM runs WHERE team='a' AND id='run'`,
			retry[0], 100*(i+1), i+1, i+1, i+1, retry[1])
	}
	health := func() []string {
		t.Helper()
		rows, err := tenant.PipelineHealth(t.Context(), 10)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		return ids
	}
	if got := health(); !slices.Equal(got, []string{"retry-2"}) {
		t.Fatalf("pipeline health before any mark = %v, want the newest retry", got)
	}
	rewriteSchemaExec(t, s.db, `INSERT INTO run_retirements(team,run_id,reason,marked_at,next_at) VALUES ('a','retry-1','max_age_days',1,1)`)

	tree, err := tenant.ListRunRetryTree(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	var members []string
	for _, member := range tree {
		members = append(members, member.ID)
	}
	if !slices.Equal(members, []string{"run", "retry-2"}) {
		t.Fatalf("retry tree = %v, want the root and the retry beyond the marked one", members)
	}
	run, err := tenant.GetRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if run.RetriedAs != "" {
		t.Fatalf("run names %q as its latest retry, a run retention is deleting", run.RetriedAs)
	}
	views, err := tenant.ListRunViews(t.Context(), 0, math.MaxInt64, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range views {
		if view.Snapshot.Run.ID == "retry-1" {
			t.Fatal("run views list a run retention is deleting")
		}
	}
	trends, err := tenant.ListRunTrends(t.Context(), now.Add(-24*time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, trend := range trends {
		if trend.RunID == "retry-1" {
			t.Fatal("run trends count a run retention is deleting")
		}
	}
	rewriteSchemaExec(t, s.db, `INSERT INTO run_retirements(team,run_id,reason,marked_at,next_at) VALUES ('a','retry-2','max_age_days',1,1)`)
	if got := health(); !slices.Equal(got, []string{"run"}) {
		t.Fatalf("pipeline health with the newest retries marked = %v, want the newest run retention keeps", got)
	}
}
