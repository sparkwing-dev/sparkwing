package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

type stalledBlobStore struct{ blob.Store }

func (stalledBlobStore) Put(ctx context.Context, _ blob.PutRequest) (blob.Receipt, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		return blob.Receipt{}, errors.New("upload has no deadline")
	}
	<-ctx.Done()
	return blob.Receipt{}, ctx.Err()
}

func TestPublicationBoundsAStalledUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempt := runspec.AttemptIdentity{Team: "a", RunID: "run", NodeID: "job", Attempt: 1, Generation: 1}
		open := func(context.Context, blob.Digest) (io.ReadCloser, int64, error) {
			return io.NopCloser(bytes.NewReader(nil)), 0, nil
		}
		selected := blob.RecordLookupResult{Record: blob.Record{Digest: blob.Digest(strings.Repeat("0", 64))}}
		started := time.Now()
		_, err := publishLocalRecord(t.Context(), stalledBlobStore{}, nil, blob.Authority{}, attempt, open, selected)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stalled upload = %v, want its own deadline", err)
		}
		if took := time.Since(started); took != limits.DataUploadURLTTL {
			t.Errorf("stalled upload ended after %v, want its URL's lifetime %v", took, limits.DataUploadURLTTL)
		}
	})
}

func TestPublicationStopsWhenTheControllerNeverAcceptsTheFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		finished := time.Now()
		var local runstate.LocalPublication
		local.Run.ID, local.Run.Spec, local.Run.FinishedAt, local.Run.Plan = "local-run", &runspec.Spec{}, &finished, []byte(`{}`)
		local.Run.Request.Request = runspec.Request{Version: 1, Pipeline: "gate", Mode: runspec.IntakeExecute, Origin: runspec.OriginLocal, Dispatch: runspec.DispatchHost}
		answer := func(status int, value any) (*http.Response, error) {
			body, err := json.Marshal(value)
			return engineResponse(status, string(body)), err
		}
		finishes := 0
		options := EngineOptions{URL: "http://controller", HTTP: &http.Client{Transport: engineTransport(func(r *http.Request) (*http.Response, error) {
			switch r.Method + " " + r.URL.Path {
			case "POST /api/v1/runs":
				return answer(http.StatusCreated, controllerwire.CreateRunResponse{RunID: "published", Number: 1, Inputs: runspec.DisplayRequest(local.Run.Request), WriteScope: "manual:account:main"})
			case "POST /api/v1/tokens":
				return answer(http.StatusCreated, controllerwire.CreatedToken{Capability: "publish-token", Prefix: "publisher", Team: "team", Principal: "account", Grants: []string{"data.write"}})
			case "POST /api/v1/runs/published/plan":
				return answer(http.StatusOK, controllerwire.PlanAccepted{Plan: json.RawMessage(`{}`), Notices: []engineid.Notice{}})
			case "POST /api/v1/runs/published/finish":
				finishes++
				return nil, syscall.ECONNREFUSED
			case "DELETE /api/v1/tokens/publisher":
				return engineResponse(http.StatusNoContent, ""), nil
			}
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			return nil, syscall.ECONNREFUSED
		})}}
		ctx, cancel := context.WithTimeout(t.Context(), 24*time.Hour)
		defer cancel()
		_, err := PublishLocalRun(ctx, options, PublicationInput{State: local})
		if took := time.Since(finished); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "finish the published run: the controller did not accept it within 3m0s") || took != limits.DefaultLease || finishes < 2 {
			t.Fatalf("publication ended after %v and %d finish attempts: %v; want a retried finish to end after %v", took, finishes, err, limits.DefaultLease)
		}
	})
}
