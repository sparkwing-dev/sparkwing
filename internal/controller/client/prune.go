package client

import (
	"context"
	"net/url"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

var _ controllerwire.RunPruner = (*engineClient)(nil)

// NewRunPruner selects and deletes runs through the shared controller transport.
func NewRunPruner(options EngineOptions) (controllerwire.RunPruner, error) {
	return newEngineClient(options)
}

var _ controllerwire.RunPinner = (*engineClient)(nil)

// NewRunPinner pins and unpins runs through the shared controller transport.
func NewRunPinner(options EngineOptions) (controllerwire.RunPinner, error) {
	return newEngineClient(options)
}

func (c *engineClient) PinRun(ctx context.Context, run string, pinned bool) (controllerwire.RunPin, error) {
	if !validSelector(run) {
		return controllerwire.RunPin{}, &apierr.Error{Code: apierr.BadRequest, Message: "invalid run selector"}
	}
	method := "PUT"
	if !pinned {
		method = "DELETE"
	}
	var out controllerwire.RunPin
	err := c.request(ctx, method, "/api/v1/runs/{run}/pin", "/api/v1/runs/"+url.PathEscape(run)+"/pin", "", nil, &out)
	return out, err
}

func (c *engineClient) DeleteRun(ctx context.Context, run string) error {
	if !validSelector(run) {
		return &apierr.Error{Code: apierr.BadRequest, Message: "invalid run selector"}
	}
	return c.request(ctx, "DELETE", "/api/v1/runs/{run}", "/api/v1/runs/"+url.PathEscape(run), "", nil, nil)
}
