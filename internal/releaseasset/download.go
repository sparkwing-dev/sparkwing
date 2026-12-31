package releaseasset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// HTTPStatusError reports a failed release request.
type HTTPStatusError struct{ Code int }

func (e HTTPStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

// Size limits for Download. An executable is of the order of 100 MB; a signature, checksum list or version index is
// tens of kilobytes.
const (
	MaxExecutableBytes = 512 << 20
	MaxMetadataBytes   = 1 << 20
)

const (
	// safety: an origin that accepts a connection and never answers fails here; dial and TLS keep net/http's bounds.
	// Thirty seconds matches net/http's own dial bound, so no stage waits longer than another.
	headerTimeout = 30 * time.Second
	// safety: a body that stalls after its headers ends here. The largest asset is an executable of the order of
	// 100 MB, so half an hour admits a link of roughly half a megabit a second.
	requestTimeout = 30 * time.Minute
)

// NewClient returns a client for Download that keeps the installed default transport and fails a request whose
// response headers do not arrive.
func NewClient() *http.Client {
	client := *http.DefaultClient //nolint:forbidigo // Download limits each request; the copy keeps an installed transport.
	if installed, ok := http.DefaultTransport.(*http.Transport); ok && client.Transport == nil {
		transport := installed.Clone()
		transport.ResponseHeaderTimeout = headerTimeout
		client.Transport = transport
	}
	return &client
}

// Download fetches release bytes, using GitHub's asset API after a web-route
// server failure or timeout. Each request has its own time limit, inside any
// deadline ctx carries. Callers must authenticate the returned bytes.
// A body longer than maxBytes is refused.
func Download(ctx context.Context, client *http.Client, address string, maxBytes int64) ([]byte, error) {
	fetch := func(address, accept string, limit int64) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, requestTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", accept)
		resp, err := client.Do(req)
		if err != nil {
			var failed *url.Error
			if errors.As(err, &failed) {
				if u, parseErr := url.Parse(failed.URL); parseErr == nil {
					// safety: a release host redirects to signed asset URLs, and this error reaches terminals and logs.
					u.RawQuery = ""
					failed.URL = u.Redacted()
				}
			}
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, HTTPStatusError{Code: resp.StatusCode}
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err == nil && int64(len(body)) > limit {
			err = fmt.Errorf("download exceeds %d-byte limit", limit)
		}
		return body, err
	}
	body, err := fetch(address, "application/octet-stream", maxBytes)
	var status HTTPStatusError
	if err == nil || ctx.Err() != nil || !(os.IsTimeout(err) || errors.As(err, &status) && status.Code >= 500 && status.Code < 600) {
		return body, err
	}
	u, parseErr := url.Parse(address)
	if parseErr != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 6 || parts[2] != "releases" || parts[3] != "download" {
		return nil, err
	}
	api := "https://api.github.com/repos/" + parts[0] + "/" + parts[1] + "/releases/"
	metadata, err := fetch(api+"tags/"+url.PathEscape(parts[4]), "application/vnd.github+json", 4<<20)
	if err != nil {
		return nil, fmt.Errorf("release API lookup: %w; retry the release download or contact support through the console Help menu with the release tag", err)
	}
	var release struct {
		Assets []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(metadata, &release); err != nil {
		return nil, fmt.Errorf("release API lookup: %w", err)
	}
	for _, asset := range release.Assets {
		if asset.Name == parts[5] && asset.ID > 0 {
			return fetch(api+"assets/"+strconv.FormatInt(asset.ID, 10), "application/octet-stream", maxBytes)
		}
	}
	return nil, fmt.Errorf("release API has no asset %q for tag %s", parts[5], parts[4])
}
