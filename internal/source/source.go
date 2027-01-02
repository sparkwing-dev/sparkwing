package source

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"
)

type Spec struct {
	RepoKey           string
	RemoteURL         string
	SHA               string
	PipelineSHA       string
	CommittedCheckout bool
	DefaultBranch     string
	LocalCheckout     string
	PipelineDir       string
	Checkout          runspec.CheckoutPolicy
	Engine            *engineid.Identity
	BundleDigest      string
}

type Access interface {
	GitCredential(context.Context, Spec) (Credential, error)
	BundleURL(context.Context, string) (string, error)
}

type Credential struct {
	Kind              string
	Host              string
	Username          string
	Secret            string
	KnownHosts        string
	ExtraRepositories []string
}

type EngineResolver interface {
	Resolve(context.Context, engineid.Pin, releaseasset.Target) (engine.Resolved, error)
	Ensure(context.Context, engineid.Identity, releaseasset.Target) (engine.Resolved, error)
}

type Options struct {
	DiagnosticRunID  string
	Timing           func(context.Context, Timing)
	Prepared         *Prepared
	LocalBundle      string
	Workspace        string
	RunRoot          string
	Run              string
	Lineage          runspec.Lineage
	pipelineCheckout bool
	Access           Access
	Engines          EngineResolver
	Target           releaseasset.Target
	SDK              engineid.SDKKind
	// ReadPin defaults to engine.ReadPin and must not execute repository code.
	ReadPin          func(string, engineid.SDKKind) (engineid.Pin, error)
	InstallSDK       func(context.Context, engine.Resolved, engine.SDKInstallRequest) (engine.SDKCommand, error)
	BuildEnvironment func(procenv.Kind, procenv.Base, procenv.Runtime) (procenv.Env, error)
	BundleTransport  http.RoundTripper
	// ResolveRef reads an exact qualified ref through host authority. An absent ref
	// returns an empty commit and nil error; nil uses Git with Access.
	ResolveRef func(context.Context, string) (string, error)
	ReadFile   func(ctx context.Context, sha, name string) ([]byte, bool, error)
	LookupHost sourceurl.Lookup
	Base       procenv.Base
	GitAccess  GitAccess
}

type Timing struct {
	Cache      *engine.SDKCache `json:"cache,omitempty"`
	Stage      string           `json:"stage"`
	StartedAt  time.Time        `json:"started_at"`
	DurationMS int64            `json:"duration_ms"`
	Success    bool             `json:"success"`
	Reused     bool             `json:"reused,omitempty"`
}

// GitAccess selects whose credentials fetch remote source; hosts derive it from authenticated placement.
type GitAccess uint8

const (
	GitAccessTeam GitAccess = iota
	GitAccessOwner
)

func (o Options) ownerGit() bool { return o.GitAccess == GitAccessOwner }

type Entry struct {
	Engine    engine.Resolved
	Directory string
	Command   []string
	// Code is builtcode's measurement of this entry, relayed unread.
	Code              json.RawMessage
	RepoKey           string
	SHA               string
	DefaultBranch     string
	ownedDirectory    string
	pipelineCheckout  string
	pipelineEntry     *Entry
	checkoutDirectory string
	releaseSDK        func() error
	cacheBytesFetched int64
	retry             bool
}

// DecidedForRetry reports that a retry, or its child, chose between its checkout and the recorded commit. The accepted
// run must prepare its source again so that every job follows one stored choice.
func (e *Entry) DecidedForRetry() bool { return e.retry }

func (e *Entry) CheckoutDirectory() string { return e.checkoutDirectory }

func (s Spec) PipelineSource() Spec {
	s.SHA, s.PipelineSHA, s.CommittedCheckout = s.PipelineSHA, "", true
	return s
}
