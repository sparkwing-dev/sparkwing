package controller

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/deployment"
	"github.com/sparkwing-dev/sparkwing/internal/deployment/deploymenttest"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestStorageRetentionWriteChecksDeploymentAndCaller(t *testing.T) {
	const path = "/api/v1/operator/object-store/settings"
	const update = `{"retention":{"run_retention_days":7}}`
	for _, cfg := range []deployment.Config{deploymenttest.Local(t, ""), deploymenttest.Team(t), deploymenttest.Cloud(t, "https://controller.test")} {
		t.Run(string(cfg.Kind()), func(t *testing.T) {
			st := newStoreForAuth(t)
			var logs bytes.Buffer
			api := NewDeployment(st, cfg, slog.New(slog.NewTextHandler(&logs, nil))).HTTP().API
			member, _, err := teststore.ProvisionCredential(t.Context(), st, capability.ProvisionSpec{
				Kind: capability.ProvisionMember, Team: string(store.DefaultTeam),
				Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "storage-admin"},
				Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.TeamAdmin},
				ExpiresAt: teststore.CredentialExpiry(teststore.Now(st), 0),
			})
			if err != nil {
				t.Fatal(err)
			}
			call := func(ctx context.Context, bearer, body string, want int, message string) {
				t.Helper()
				req := httptest.NewRequest(http.MethodPut, "https://controller.test"+path, strings.NewReader(body)).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				if bearer != "" {
					req.Header.Set("Authorization", "Bearer "+bearer)
				}
				rec := httptest.NewRecorder()
				api.ServeHTTP(rec, req)
				if rec.Code != want || !strings.Contains(rec.Body.String(), message) {
					t.Fatalf("%s got %d, want %d and %q: %s", cfg.Kind(), rec.Code, want, message, rec.Body.String())
				}
			}
			ctx := t.Context()
			call(ctx, "", update, http.StatusUnauthorized, "")
			call(ctx, member, update, http.StatusForbidden, "operation requires operator.object_store or operator.console\"")
			uid := uint32(1000)
			peer := localhostwire.LocalPeerIdentity{GOOS: "linux", UID: &uid}
			socket := localhostwire.WithLocalSocketPeer(ctx, peer)
			if cfg.MultiTeam() {
				call(socket, "", update, http.StatusForbidden, "operation requires operator.object_store or operator.console\"")
			} else {
				call(localhostwire.WithLocalPeer(ctx, peer), "", update, http.StatusForbidden, "local retention updates require the local API socket")
				for _, body := range []string{`{"audit_retention_days":1}`, `{"database_alarm_bytes":1}`, `{"default_tier":"free"}`, `{"audit_retention_days":null,"run_retention_days":7}`} {
					call(socket, "", body, http.StatusBadRequest, "local owners can change only run and node metric retention")
				}
				call(socket, "", `{"retention":null}`, http.StatusBadRequest, "specify at least one retention window")
				for _, body := range []string{
					`{"retention":{"run_retention_days":7},"run_retention_days":null}`,
					`{"retention":{"run_retention_days":7},"node_metric_retention_days":0}`,
					`{"retention":{"audit_retention_days":7}}`,
				} {
					call(socket, "", body, http.StatusBadRequest, "invalid storage settings request")
				}
				call(socket, "", `{"run_retention_days":106752}`, http.StatusBadRequest, `"code":"bad_request","message":"retention requires at most 106751 days"`)
				call(socket, "", update, http.StatusOK, `"run_retention_days":7`)
				if count := strings.Count(logs.String(), `msg="storage settings updated"`); count != 1 {
					t.Fatalf("storage update log count = %d, want 1", count)
				}
			}
			if cfg.DeploymentBearer() {
				raw, _, err := teststore.ProvisionCredential(ctx, st, capability.ProvisionSpec{Kind: capability.ProvisionBootstrap})
				if err != nil {
					t.Fatal(err)
				}
				call(ctx, raw, `{"audit_retention_days":45,"run_retention_days":10}`, http.StatusOK, `"audit_retention_days":45`)
				call(ctx, raw, update, http.StatusOK, `"audit_retention_days":45`)
			}
		})
	}
}
