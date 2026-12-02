package store

import (
	"errors"
	"strings"
	"testing"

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
