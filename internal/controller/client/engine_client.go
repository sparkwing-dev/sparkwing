package client

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// EngineOptions keeps credentials in the transport and permits api.sock dialing
// through HTTP. The client uses C2's route retry metadata and shared wire types.
type EngineOptions struct {
	URL    string
	HTTP   *http.Client
	Bearer func(context.Context) (string, error)
	// Launcher selects /launcher/claim; the credential must independently hold claims.launch.
	Launcher        bool
	CompactExchange bool
	// Calls, when set with a positive CallBound, carries controller calls in place of HTTP and must impose no fixed
	// timeout of its own: each call, with its retries and its reply, instead ends CallBound after it starts, plus any
	// snapshot wait it asks the controller to hold. HTTP still carries storage, log and source transfers.
	Calls     *http.Client
	CallBound time.Duration
}

// NewEngineClient supplies the same controller API to every fetched engine.
// It decodes errors once with apierr.DecodeInner, preserves unknown additive
// fields/codes, and branches on codes rather than treating every 409 as lease loss.
// Claim with one trigger kind and RunID uses /runs/{run}/claim, including here.
// Otherwise Launcher selects /launcher/claim and ordinary claims use /runners/claim.
// Here intake is never transparently retried: replay cannot reproduce HereBearer.
func NewEngineClient(options EngineOptions) (controllerwire.Controller, error) {
	return newEngineClient(options)
}

// NewRunReader uses the authenticated controller transport for public run views.
func NewRunReader(options EngineOptions) (controllerwire.RunReader, error) {
	return newEngineClient(options)
}

func newEngineClient(options EngineOptions) (*engineClient, error) {
	base, err := url.Parse(options.URL)
	if err != nil || base == nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, &apierr.Error{Code: apierr.BadRequest, Message: "controller URL must be an HTTP(S) base URL without credentials, query or fragment"}
	}
	if (options.Calls != nil) != (options.CallBound > 0) {
		return nil, &apierr.Error{Code: apierr.BadRequest, Message: "controller call client and call bound must be set together"}
	}
	hc := http.Client{Timeout: 30 * time.Second}
	if options.HTTP != nil {
		hc = *options.HTTP
	}
	// safety: credentials and private execution inputs must stay at the selected controller.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &engineClient{base: strings.TrimRight(base.String(), "/"), http: &hc, bearer: options.Bearer, launcher: options.Launcher, compactExchange: options.CompactExchange}
	if options.Calls != nil {
		calls := *options.Calls
		calls.CheckRedirect = hc.CheckRedirect
		c.calls, c.callBound = &calls, options.CallBound
	}
	return c, nil
}
