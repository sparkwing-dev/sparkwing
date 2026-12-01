package client

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

const maxAPIResponseBytes = 8 << 20

// APIBaseURL addresses HTTP requests carried by the private controller socket.
const APIBaseURL = "http://sparkwing-api"

// RequestTimeout bounds a private controller request.
const RequestTimeout = 45 * time.Second

// NewAPIClient carries HTTP over the private socket and refuses redirects.
func NewAPIClient(socket string) *http.Client {
	return newAPIClient(socket, RequestTimeout)
}

func newAPIClient(socket string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return wingd.DialSocket(ctx, socket, 5*time.Second)
			},
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: timeout,
		},
	}
}

// NewAPICallClient carries HTTP over the private socket without RequestTimeout, for callers that bound each request
// themselves.
func NewAPICallClient(socket string) *http.Client {
	return newAPIClient(socket, 0)
}
