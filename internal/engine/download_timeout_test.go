package engine

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

func TestDefaultClientEndsAStalledDownload(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		want   time.Duration
	}{
		"no headers":   {"", downloadHeaderTimeout},
		"stalled body": {"HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nhalf", downloadTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			resolver, err := NewResolver(Config{CacheDirectory: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			reader, err := newPolicyReader()
			if err != nil {
				t.Fatal(err)
			}
			for owner, configured := range map[string]*http.Client{"resolver": resolver.config.HTTPClient, "policy reader": reader.config.HTTPClient} {
				t.Run(owner, func(t *testing.T) {
					standard, ok := configured.Transport.(*http.Transport)
					if !ok {
						t.Fatalf("default transport = %T, want a bounded *http.Transport", configured.Transport)
					}
					synctest.Test(t, func(t *testing.T) { requireStallEnds(t, *configured, standard.Clone(), tc.answer, tc.want) })
				})
			}
		})
	}
}

func requireStallEnds(t *testing.T, client http.Client, transport *http.Transport, answer string, want time.Duration) {
	t.Helper()
	near, far := net.Pipe()
	defer far.Close()
	transport.Proxy = nil
	transport.DialContext = func(context.Context, string, string) (net.Conn, error) { return near, nil }
	defer transport.CloseIdleConnections()
	client.Transport = transport
	go func() {
		if _, err := http.ReadRequest(bufio.NewReader(far)); err != nil {
			return
		}
		_, _ = io.WriteString(far, answer)
	}()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://releases.test/asset", nil)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	response, err := client.Do(request)
	if err == nil {
		_, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
	}
	if elapsed := time.Since(started); !os.IsTimeout(err) || elapsed != want {
		t.Fatalf("stalled download ended after %s with %v, want a timeout after %s", elapsed, err, want)
	}
}

func TestDefaultClientKeepsTheInstalledTransport(t *testing.T) {
	standard := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = standard })
	http.DefaultTransport = &http.Transport{MaxConnsPerHost: 7}
	if got, ok := defaultHTTPClient().Transport.(*http.Transport); !ok || got.MaxConnsPerHost != 7 || got.ResponseHeaderTimeout != downloadHeaderTimeout {
		t.Fatalf("installed *http.Transport became %+v, want it bounded and otherwise unchanged", got)
	}
	http.DefaultTransport = installedTransport(func(*http.Request) (*http.Response, error) { return nil, io.EOF })
	if client := defaultHTTPClient(); client.Transport != nil {
		t.Fatalf("installed RoundTripper replaced by %T", client.Transport)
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
