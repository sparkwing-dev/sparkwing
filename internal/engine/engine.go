package engine

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/toolchain"
)

const (
	GoModule           = "github.com/sparkwing-dev/sparkwing/sparkwing"
	HostModule         = "github.com/sparkwing-dev/sparkwing"
	typeScriptPackage  = "@sparkwing/sdk"
	UpgradeCommand     = "sparkwing pipeline upgrade"
	VersionIndexFormat = 1
)

type Resolved struct {
	Identity           engineid.Identity
	Target             releaseasset.Target
	AssetDigest        string
	Executable         string
	Notices            []engineid.Notice
	verification       *cacheVerification
	verifiedIdentity   engineid.Identity
	retainedExecutable string
	retainedIdentity   engineid.Identity
	stamp              fileStamper
}

type ReleaseBundle struct {
	Manifest          []byte
	ManifestSignature []byte
	Asset             []byte
	AssetSignature    []byte
}

type VerifiedRelease struct {
	version string
	target  releaseasset.Target
	asset   releaseasset.Verified
	bundle  ReleaseBundle
	keys    []ed25519.PublicKey
}

// Config supplies machine-owned storage and transport, never repository-selected trust roots or URLs.
type Config struct {
	CacheDirectory      string
	LocalBuildDirectory string
	ShippedDirectory    string
	Mode                toolchain.Mode
	HTTPClient          *http.Client
	BuildVersion        string
	LocalOnly           bool
	FullVerify          bool
	TrustedKeys         []ed25519.PublicKey
}

type Resolver struct {
	config    Config
	indexMu   sync.Mutex
	index     VerifiedIndex
	checkedAt time.Time
	indexErr  error
	notice    sync.Once
	command   func(context.Context, string, string, ...string) error
	installed func() (string, error)
	stamp     fileStamper
}

type Restriction struct {
	Version     string    `json:"version"`
	Reason      string    `json:"reason"`
	Security    bool      `json:"security"`
	AnnouncedAt time.Time `json:"announced_at"`
	EffectiveAt time.Time `json:"effective_at"`
}

type VersionIndex struct {
	SDKs        []SDKRelease           `json:"sdks"`
	Format      int                    `json:"format"`
	PublishedAt time.Time              `json:"published_at"`
	Latest      string                 `json:"latest"`
	Minimum     Restriction            `json:"minimum"`
	Revoked     []Restriction          `json:"revoked"`
	Versions    []engineid.VersionInfo `json:"versions"`
}

type SDKRelease struct {
	Language     engineid.SDKKind `json:"language"`
	Version      string           `json:"version"`
	Protocol     int              `json:"protocol"`
	SourceDigest string           `json:"source_digest"`
	Revoked      *Restriction     `json:"revoked,omitempty"`
}

type SignedIndex struct {
	Body      []byte
	Signature []byte
}

type VerifiedIndex struct {
	index       VersionIndex
	signed      SignedIndex
	verifiedAt  time.Time
	development bool
	offline     bool
	localCache  bool
}

type IndexResult struct {
	Index    VerifiedIndex
	Fallback bool
	Notices  []engineid.Notice
}
