//go:build qatrust

package engine

import (
	"net/url"
	"strings"
)

const (
	indexHost                = "qa-releases.sparkwing.dev"
	VersionIndexURL          = "https://qa-releases.sparkwing.dev/versions.json"
	VersionIndexSignatureURL = "https://qa-releases.sparkwing.dev/versions.json.sig"
	ReleaseBase              = "https://qa-releases.sparkwing.dev/releases/download"
	QATrust                  = true
)

func releaseAssetURL(u *url.URL) bool {
	return u.Host == indexHost && strings.HasPrefix(u.Path, "/releases/download/")
}
