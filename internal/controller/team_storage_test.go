package controller_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/deployment"
	"github.com/sparkwing-dev/sparkwing/internal/deployment/deploymenttest"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func storageRetentionServer(t *testing.T, multiTeam bool) (*store.Store, *controller.Server) {
	t.Helper()
	s, err := teststore.OpenExisting(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	old := time.Now().Add(-120 * 24 * time.Hour).UnixNano()
	if _, err := teststore.SQL(t, s).Exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days) VALUES (?,'old',1,'fixture','failed',?,'fixture',1,'gh:1','host','execute','fixture',?,?,'r30',30)`, store.DefaultTeam, []byte(`{}`), old, old); err != nil {
		t.Fatal(err)
	}
	// safety: a newer run on the branch keeps the floor's last finished run, so only the old one can expire.
	if _, err := teststore.SQL(t, s).Exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days) VALUES (?,'latest',2,'fixture','failed',?,'fixture',1,'gh:1','host','execute','fixture',?,?,'r30',30)`, store.DefaultTeam, []byte(`{}`), time.Now().UnixNano(), time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	var cfg deployment.Config
	if multiTeam {
		cfg = deploymenttest.Team(t)
	}
	srv := controller.NewDeployment(s, cfg, nil)
	return s, srv
}

func TestAMultiTeamStoragePassSeedsRetentionAndReleasesOldRuns(t *testing.T) {
	s, srv := storageRetentionServer(t, true)
	for range 2 {
		srv.MaintainStorage(t.Context())
		srv.RetireRuns(t.Context())
	}
	settings, err := s.AsOperator().StorageSettings(t.Context())
	if err != nil || settings.RunRetentionDays != 90 || settings.NodeMetricRetentionDays != 0 {
		t.Fatalf("cloud policy=%+v: %v", settings, err)
	}
	var count int
	if err := teststore.SQL(t, s).QueryRow("SELECT COUNT(*) FROM runs WHERE id='old'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired runs=%d: %v", count, err)
	}
}

func TestASingleTeamControllerKeepsItsOperatorsRetention(t *testing.T) {
	s, srv := storageRetentionServer(t, false)
	srv.MaintainStorage(t.Context())
	srv.RetireRuns(t.Context())
	settings, err := s.AsOperator().StorageSettings(t.Context())
	if err != nil || settings.RunRetentionDays != 0 {
		t.Fatalf("self-hosted policy=%+v: %v", settings, err)
	}
	var count int
	if err := teststore.SQL(t, s).QueryRow("SELECT COUNT(*) FROM runs WHERE id='old'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("retained runs=%d: %v", count, err)
	}
}

func TestAStorageRetentionPassReleasesRunsPastOperatorRetention(t *testing.T) {
	s, srv := storageRetentionServer(t, false)
	if err := s.AsOperator().WriteStorageSettings(t.Context(), teststore.OperatorAuthorized(t, s, ""), store.StorageSettings{RunRetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	// safety: the first pass marks the expired run and reports more work, so the worker runs the pass that deletes it
	// at once; the pass after that finds nothing left.
	if more := srv.RetireRuns(t.Context()); !more {
		t.Fatal("a pass that marked an expired run reported no more work")
	}
	if more := srv.RetireRuns(t.Context()); more {
		t.Fatal("the pass that deleted the one marked run reported more work")
	}
	var count int
	if err := teststore.SQL(t, s).QueryRow("SELECT COUNT(*) FROM runs WHERE id='old'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("retained expired run=%d: %v", count, err)
	}
}

func TestRunRetirementDeletesLogObjectsAndTheLocalRunDirectory(t *testing.T) {
	s, srv := storageRetentionServer(t, false)
	objectDirectory, runs := t.TempDir(), paths.PathsAt(t.TempDir())
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: objectDirectory, Endpoint: "http://local", SigningKey: bytes.Repeat([]byte{42}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithDataObjects(objects).WithDashboard(controller.Dashboard{Local: true, Paths: runs})
	key := "logs/r30/teams/" + string(store.DefaultTeam) + "/runs/old/segment-1"
	for _, file := range []string{filepath.Join(objectDirectory, filepath.FromSlash(key)), filepath.Join(runs.RunDir("old"), "logs", "job.log")} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("log"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`INSERT INTO log_streams(team,run_id,id,subject_kind,generation,unit_kind,prefix,retention_class,created_at,updated_at) VALUES (?,'old','stream','owner_unit',1,'plan','fixture','r30',1,1)`,
		`INSERT INTO log_slots(team,run_id,stream_id,generation,n,size,committed,object_key,created_at) VALUES (?,'old','stream',1,1,3,1,'` + key + `',1)`,
	} {
		if _, err := teststore.SQL(t, s).Exec(statement, store.DefaultTeam); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AsOperator().WriteStorageSettings(t.Context(), teststore.OperatorAuthorized(t, s, ""), store.StorageSettings{RunRetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	for pass := 0; srv.RetireRuns(t.Context()); pass++ {
		if pass == 3 {
			t.Fatal("run retention still reports more work after deleting one run with one log object")
		}
	}
	var count int
	if err := teststore.SQL(t, s).QueryRow("SELECT (SELECT COUNT(*) FROM runs WHERE id='old') + (SELECT COUNT(*) FROM log_slots) + (SELECT COUNT(*) FROM run_retirements)").Scan(&count); err != nil || count != 0 {
		t.Fatalf("rows left after retirement=%d: %v", count, err)
	}
	for _, gone := range []string{filepath.Join(objectDirectory, filepath.FromSlash(key)), runs.RunDir("old")} {
		if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s after retirement: %v, want it gone", gone, err)
		}
	}
}
