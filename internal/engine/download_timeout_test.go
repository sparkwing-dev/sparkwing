package engine

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
)

func TestDefaultClientBoundsResponseHeaders(t *testing.T) {
	resolver, err := NewResolver(Config{CacheDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := newPolicyReader()
	if err != nil {
		t.Fatal(err)
	}
	want := releaseasset.NewClient().Transport.(*http.Transport).ResponseHeaderTimeout
	for owner, configured := range map[string]*http.Client{"resolver": resolver.config.HTTPClient, "policy reader": reader.config.HTTPClient} {
		if transport, ok := configured.Transport.(*http.Transport); !ok || want == 0 || transport.ResponseHeaderTimeout != want {
			t.Errorf("%s transport = %+v, want response headers bounded to %s", owner, configured.Transport, want)
		}
	}
}

type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func (stalledBody) Close() error               { return nil }

func TestStalledIndexFetchFallsBackToCachedPolicy(t *testing.T) {
	key := testSigningKey(t)
	policy, now := policyFixture()
	dir := t.TempDir()
	cached, err := VerifyIndex(signPolicy(t, key, policy), now, signingKeys(key))
	if err != nil {
		t.Fatal(err)
	}
	stalled := &http.Client{Transport: installedTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: stalledBody{r.Context()}}, nil
	})}
	synctest.Test(t, func(t *testing.T) {
		resolver, err := NewResolver(Config{CacheDirectory: dir, TrustedKeys: signingKeys(key), HTTPClient: stalled})
		if err != nil {
			t.Fatal(err)
		}
		if err := resolver.saveIndex(cached); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		result, err := resolver.Index(t.Context(), now)
		if err != nil || result.Index.index.Latest != policy.Latest || len(result.Notices) == 0 {
			t.Fatalf("stalled refresh = %+v, %v; want cached policy with a notice", result, err)
		}
		if elapsed := time.Since(started); elapsed != indexFetchTimeout {
			t.Fatalf("stalled refresh held the policy lock for %s, want %s", elapsed, indexFetchTimeout)
		}
	})
}

func TestOversizedDownloadsAreRefusedBeforeVerification(t *testing.T) {
	r, transport, _, _, now := fixtureResolver(t)
	oversized := []byte(strings.Repeat("x", releaseasset.MaxMetadataBytes+1))
	want := fmt.Sprintf("%d-byte limit", releaseasset.MaxMetadataBytes)
	transport.responses[VersionIndexURL] = oversized
	if _, err := r.Index(t.Context(), now); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("oversized version index = %v, want a size refusal", err)
	}
	transport.responses[ReleaseBase+"/v0.20.0/SHA256SUMS"] = oversized
	target := releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: "linux", GOARCH: "amd64"}
	if _, err := r.fetchRelease(t.Context(), "v0.20.0", target); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("oversized checksum list = %v, want a size refusal", err)
	}
}
