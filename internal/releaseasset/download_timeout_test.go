package releaseasset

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

func TestDownloadEndsAStalledTransfer(t *testing.T) {
	for name, tc := range map[string]struct {
		client *http.Client
		answer string
		want   time.Duration
	}{
		"no headers":                      {NewClient(), "", headerTimeout},
		"stalled body":                    {NewClient(), "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nhalf", requestTimeout},
		"no headers, client has no limit": {&http.Client{Transport: &http.Transport{}}, "", requestTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			standard, ok := tc.client.Transport.(*http.Transport)
			if !ok {
				t.Fatalf("transport = %T, want *http.Transport", tc.client.Transport)
			}
			synctest.Test(t, func(t *testing.T) {
				near, far := net.Pipe()
				defer far.Close()
				transport := standard.Clone()
				transport.Proxy = nil
				transport.DialContext = func(context.Context, string, string) (net.Conn, error) { return near, nil }
				defer transport.CloseIdleConnections()
				client := *tc.client
				client.Transport = transport
				go func() {
					if _, err := http.ReadRequest(bufio.NewReader(far)); err != nil {
						return
					}
					_, _ = io.WriteString(far, tc.answer)
				}()
				started := time.Now()
				_, err := Download(t.Context(), &client, "http://releases.test/asset", MaxMetadataBytes)
				if elapsed := time.Since(started); !os.IsTimeout(err) || elapsed != tc.want {
					t.Fatalf("stalled download ended after %s with %v, want a timeout after %s", elapsed, err, tc.want)
				}
			})
		})
	}
}

func TestNewClientKeepsTheInstalledTransport(t *testing.T) {
	standard := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = standard })
	http.DefaultTransport = &http.Transport{MaxConnsPerHost: 7}
	if got, ok := NewClient().Transport.(*http.Transport); !ok || got.MaxConnsPerHost != 7 || got.ResponseHeaderTimeout != headerTimeout {
		t.Fatalf("installed *http.Transport became %+v, want it bounded and otherwise unchanged", got)
	}
	http.DefaultTransport = downloadTransport(func(*http.Request) (*http.Response, error) { return nil, io.EOF })
	if client := NewClient(); client.Transport != nil {
		t.Fatalf("installed RoundTripper replaced by %T", client.Transport)
	}
}
