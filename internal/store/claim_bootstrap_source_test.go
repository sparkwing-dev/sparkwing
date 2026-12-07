package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestBootstrapClaimSourceMatchesAcceptedSource(t *testing.T) {
	st := OpenTracedSQLiteForTest(t, filepath.Join(t.TempDir(), "state.db"), &StatementTrace{})
	st.runEnvCipher, st.auditDigests = fixtureSecretCipher(t), fixtureSecretCipher(t)
	tenant, request, _ := planFixtureWithInput(t, runspec.DispatchHost, func(in *IntakeRequest) {
		in.Request.Source.Location = runspec.SourceLocation{
			RemoteURL: "https://github.com/acme/pipeline", PipelineDir: ".sparkwing",
		}
		st.intakePolicy = fakeIntakePolicy(func(context.Context, capability.AuthorityResolver, IntakeRequest) (IntakePolicyFacts, error) {
			return IntakePolicyFacts{SourceLocation: &in.Request.Source.Location, LogRetentionClass: "r30", LogRetentionDays: 30}, nil
		})
	}, st)
	request.Seal.Resolved.Engine = engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest"}
	request.Seal.Resolved.DefaultBranch = runspec.Optional[string]{Set: true, Value: "main"}
	request.Seal.Resolved.DefaultBranchSource = runspec.DefaultBranchOriginHEAD
	if _, err := tenant.AcceptPlan(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	full, err := tenant.ReadClaimRunDocuments(ctx, request.RunID)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := tenant.s.beginSnapshotReadTx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	docs, got, err := readBootstrapClaimSpecTx(ctx, tx, tenant.team, request.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Resolved.Engine != full.Spec.Resolved.Engine || got.Resolved.DefaultBranch != full.Spec.Resolved.DefaultBranch || !reflect.DeepEqual(got.Resolved.Settings.Options, full.Spec.Resolved.Settings.Options) || !reflect.DeepEqual(docs.Request, full.Request) {
		t.Fatalf("projected source = %+v, want %+v", got, full.Spec)
	}
	if docs.Spec != nil || len(docs.Plan) != 0 {
		t.Fatal("projection retained accepted documents")
	}
}
