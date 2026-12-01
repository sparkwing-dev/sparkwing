package store_test

import (
	"math/rand/v2"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// safety: incompressible text just under the 2,660 bytes a repository path may reach in the older single-text run
// indexes on PostgreSQL, which cap an entry at 2,704 bytes.
func longRunText(seed uint64) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_/."
	random := rand.New(rand.NewPCG(seed, seed))
	b := make([]byte, 2600)
	for i := range b {
		b[i] = alphabet[random.IntN(len(alphabet))]
	}
	return string(b)
}

func TestRunsWithLongRepositoryBranchAndPipelineUpgradeAndAdmit(t *testing.T) {
	target := storetest.New(t)
	st := target.Open(t)
	tenantFor(t, st, "acme")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	schema45Store(t, target)
	location, dialect, body := target.Path(), store.DialectSQLite, `X'7B7D'`
	if location == "" {
		location, dialect, body = target.DSN(), store.DialectPostgres, `decode('7b7d','hex')`
	}
	path, branch, pipeline := longRunText(1), longRunText(2), longRunText(3)
	mutate(t, dialect, location, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,repo_display,git_branch,git_sha,dispatch,intake_mode,created_principal,created_at,started_at,log_retention_class,log_retention_days)
VALUES ('acme','long',1,'`+pipeline+`','running',`+body+`,'h',1,'git:example.com/`+path+`','example.com/`+path+`','`+branch+`','0123456789abcdef0123456789abcdef01234567','host','execute','account',1,1,'r30',30)`)
	upgraded, err := target.TryOpen()
	if err != nil {
		t.Fatalf("schema 46 upgrade over a long run: %v", err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	_, _, err = storePlanSealRequestFor(t.Context(), upgraded, "longrepo", false, func(in *store.IntakeRequest, _ *nodewire.PlanDoc) {
		in.Request.Git.Repository.Display = "https://example.com/" + path
		in.Request.Git.Ref = branch
		in.Request.Pipeline = pipeline
		in.Request.Dispatch = runspec.DispatchController
	})
	if err != nil {
		t.Fatalf("admission of a long run after the upgrade: %v", err)
	}
	var admitted int
	if err := upgraded.DB().QueryRow(storetest.Rebind(upgraded, `SELECT COUNT(*) FROM runs WHERE team='longrepo' AND repo_display=? AND git_branch=? AND pipeline=?`), "https://example.com/"+path, branch, pipeline).Scan(&admitted); err != nil || admitted != 1 {
		t.Fatalf("admitted long runs %d: %v", admitted, err)
	}
}
