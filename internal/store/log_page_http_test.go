package store_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestIdleRunLogPageStatementBudget(t *testing.T) {
	st := storetest.NewSQLite(t).Open(t)
	var run store.Run
	run.ID, run.Pipeline, run.Status = "run-idle", "test", "running"
	if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, run); err != nil {
		t.Fatal(err)
	}
	subject := blob.LogSubject{Kind: blob.LogOwnerUnit, Team: string(store.DefaultTeam), RunID: run.ID, Unit: &blob.LogUnit{Kind: blob.LogTrigger, Generation: 1}}
	subjectJSON, err := json.Marshal(subject)
	if err != nil {
		t.Fatal(err)
	}
	streamID := fmt.Sprintf("%x", sha256.Sum256(subjectJSON))
	if _, err := teststore.Exec(t.Context(), st, `INSERT INTO log_streams(team,run_id,id,subject_kind,generation,unit_kind,prefix,retention_class,created_at,updated_at)
		VALUES (?,?,?,'owner_unit',1,'trigger','logs/fixture','r30',1,1)`, store.DefaultTeam, run.ID, streamID); err != nil {
		t.Fatal(err)
	}
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: t.TempDir(), Endpoint: "https://controller.test", SigningKey: bytes.Repeat([]byte{1}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	handler := controller.New(st, nil).WithDataObjects(objects).WithPeerIdentity(func(*http.Request) capability.Subject {
		return capability.Subject{Kind: capability.SubjectLocal, ID: "local:fixture"}
	}).Handler()
	read := func(cursor string) controllerwire.LogPage {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/runs/"+run.ID+"/logs?cursor="+url.QueryEscape(cursor), nil)
		req.Header.Set("Accept", "application/json")
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		var page controllerwire.LogPage
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &page) != nil || page.NextCursor == "" {
			t.Fatalf("log page = %d %s", reply.Code, reply.Body)
		}
		return page
	}
	first := read("")
	counter := st.TestOnlyCountStatements(t)
	idle := read(first.NextCursor)
	count := counter.Take().Statements
	t.Logf("idle log page used %d statements", count)
	if len(idle.Records) != 0 || idle.NextCursor != first.NextCursor || idle.Complete {
		t.Fatalf("idle page changed: %+v", idle)
	}
	if count > 30 {
		t.Fatalf("idle log page used %d statements, want at most 30", count)
	}
}
