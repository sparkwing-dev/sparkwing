package store

import (
	"errors"
	"path/filepath"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestRetentionPeerWriteRechecksSubjectAndGrant(t *testing.T) {
	for _, change := range []string{"subject", "grant"} {
		t.Run(change, func(t *testing.T) {
			st, err := Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			op := st.AsOperator()
			ctx := t.Context()
			auth, err := op.ReadAuthentication(ctx, capability.CredentialLookup{
				Class: capability.CredentialPeer,
				Peer:  capability.Subject{Kind: capability.SubjectLocal, ID: "local:1000"},
			}, capability.RequestEvidence{})
			if err != nil {
				t.Fatal(err)
			}
			authorized := capability.Authorized{
				Principal: auth.Authorities[0].Principal,
				Access:    capability.AccessRule{Credential: capability.CredentialLocalPeer},
			}
			var replacementRefusal *apierr.Error
			err = op.WriteStorageSettings(ctx, authorized, StorageSettings{RunRetentionDays: 3})
			if !errors.As(err, &replacementRefusal) || replacementRefusal.Code != hosterr.Forbidden {
				t.Fatalf("peer replacement: got %v, want forbidden", err)
			}
			days := int64(7)
			if _, err := op.UpdateStorageRetention(ctx, authorized, &days, nil); err != nil {
				t.Fatalf("valid peer write: %v", err)
			}
			var grant string
			if err := st.db.QueryRowContext(ctx, "SELECT subject_id FROM audit_events WHERE kind='team.mutated'").Scan(&grant); err != nil || grant != string(capability.TeamAdmin) {
				t.Fatalf("retention audit grant = %q, %v", grant, err)
			}
			switch change {
			case "subject":
				authorized.Principal.Capability.Subject.ID = "local:1001"
			case "grant":
				limited := authorized.Principal.Capability
				limited.Subject.ID = "local:1002"
				limited.Grants = []capability.Grant{capability.RunsRead}
				if err := st.inTx(ctx, func(tx *storeTx) error {
					issued, err := persistIssuedCapabilityTx(ctx, tx, limited, "", nil)
					if err == nil {
						authorized.Principal.Authority.ID = issued.Capability.Prefix
						authorized.Principal.Capability.Subject = limited.Subject
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			days = 2
			_, err = op.UpdateStorageRetention(ctx, authorized, &days, nil)
			var refusal *apierr.Error
			if !errors.As(err, &refusal) || refusal.Code != hosterr.Forbidden {
				t.Fatalf("changed %s: got %v, want forbidden", change, err)
			}
			if policy, err := op.StorageSettings(ctx); err != nil || policy.RunRetentionDays != 7 {
				t.Fatalf("storage policy after refused write = %+v, %v", policy, err)
			}
		})
	}
}
