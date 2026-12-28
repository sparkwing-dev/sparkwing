package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestUpdateDownloadsAReleaseOverASlowLink(t *testing.T) {
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	path := filepath.Join(t.TempDir(), "sparkwing")
	synctest.Test(t, func(t *testing.T) {
		http.DefaultTransport = profileTransport(func(r *http.Request) (*http.Response, error) {
			body, link := io.Pipe()
			go func() {
				select {
				case <-r.Context().Done():
					link.CloseWithError(r.Context().Err())
				case <-time.After(20 * time.Minute):
					_, err := link.Write([]byte("executable"))
					link.CloseWithError(err)
				}
			}()
			return &http.Response{StatusCode: http.StatusOK, Body: body, Header: make(http.Header), Request: r}, nil
		})
		started := time.Now()
		if err := downloadFile("https://releases.test/sparkwing", path, 100); err != nil {
			t.Fatalf("slow download ended after %s: %v", time.Since(started), err)
		}
	})
	if got, err := os.ReadFile(path); err != nil || string(got) != "executable" {
		t.Fatalf("downloaded %q, %v", got, err)
	}
}
