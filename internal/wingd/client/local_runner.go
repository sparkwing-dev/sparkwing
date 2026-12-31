package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const localRunnerPath = "/api/v1/local/runners"

// LocalRunnerClient controls process instances through verified socket HTTP without starting a controller.
type LocalRunnerClient struct{ client *Client }

// NewLocalRunnerClient selects the existing controller serving home.
func NewLocalRunnerClient(home, version string) (*LocalRunnerClient, error) {
	socket, err := wingd.SocketPath(home)
	if err != nil {
		return nil, err
	}
	return &LocalRunnerClient{client: &Client{sock: socket, opts: Options{Home: home, Version: version}}}, nil
}

// Register persists a process as registered; it cannot claim until Activate succeeds.
func (c *LocalRunnerClient) Register(ctx context.Context, instance localhostwire.LocalRunnerInstance) (localhostwire.LocalRunnerInstance, error) {
	var result localhostwire.LocalRunnerInstance
	err := c.client.apiCall(ctx, http.MethodPost, localRunnerPath, instance, &result)
	if err == nil {
		expected := instance
		expected.Machine, expected.State = result.Machine, result.State
		if result != expected {
			err = &apierr.Error{Code: apierr.ProtocolError, Message: "controller changed runner registration identity"}
		} else {
			err = validateLocalRunnerInstance(result, instance.ID)
		}
	}
	return result, err
}

// Read returns the persisted identity and lifecycle state.
func (c *LocalRunnerClient) Read(ctx context.Context, id string) (localhostwire.LocalRunnerInstance, error) {
	var result localhostwire.LocalRunnerInstance
	err := c.client.apiCall(ctx, http.MethodGet, localRunnerPath+"/"+url.PathEscape(id), nil, &result)
	if err == nil {
		err = validateLocalRunnerInstance(result, id)
	}
	return result, err
}

// Watch waits for a lifecycle change and reconnects through transport outages without replaying claims.
func (c *LocalRunnerClient) Watch(ctx context.Context, id string, state runstate.LocalRunnerState) (localhostwire.LocalRunnerInstance, error) {
	wait := newRetry("watch local runner lifecycle", 0)
	for {
		var result localhostwire.LocalRunnerInstance
		err := c.client.apiCall(ctx, http.MethodGet, localRunnerPath+"/"+url.PathEscape(id)+"?wait_state="+url.QueryEscape(string(state)), nil, &result)
		if err == nil {
			return result, validateLocalRunnerInstance(result, id)
		}
		if !transientAPIError(err) {
			return result, err
		}
		if err := wait.wait(ctx, err); err != nil {
			// safety: this unbounded retry stops only when its owning context is canceled.
			return result, context.Cause(ctx)
		}
	}
}

func validateLocalRunnerInstance(instance localhostwire.LocalRunnerInstance, id string) error {
	if instance.ID != id || instance.CapabilityPrefix == "" || instance.PID <= 0 || instance.ProcessBirth == "" || instance.Version == "" || instance.BuildIdentity == "" || instance.Machine == "" || !instance.State.Known() {
		return &apierr.Error{Code: apierr.ProtocolError, Message: "controller returned an incomplete local runner instance"}
	}
	return nil
}

// Activate atomically enables this instance and drains its machine's previous active instance.
func (c *LocalRunnerClient) Activate(ctx context.Context, id string) error {
	return c.client.apiCall(ctx, http.MethodPost, localRunnerPath+"/"+url.PathEscape(id)+"/activate", nil, nil)
}

// Drain stops new claims while existing awards retain their reporting authority.
func (c *LocalRunnerClient) Drain(ctx context.Context, id string) error {
	wait := newRetry("drain local runner", 0)
	for {
		err := c.client.apiCall(ctx, http.MethodPost, localRunnerPath+"/"+url.PathEscape(id)+"/drain", nil, nil)
		if err == nil || !transientAPIError(err) {
			return err
		}
		if err := wait.wait(ctx, err); err != nil {
			return context.Cause(ctx)
		}
	}
}

// Stop records that the runner has joined its hosts and terminal acknowledgements.
func (c *LocalRunnerClient) Stop(ctx context.Context, id string) error {
	return c.client.apiCall(ctx, http.MethodPost, localRunnerPath+"/"+url.PathEscape(id)+"/stop", nil, nil)
}

// Active discovers the persisted current instance without claiming that its process is alive.
func (c *LocalRunnerClient) Active(ctx context.Context) (localhostwire.LocalRunnerInstance, error) {
	var result localhostwire.LocalRunnerInstance
	err := c.client.apiCall(ctx, http.MethodGet, localRunnerPath+"?state="+string(runstate.LocalRunnerActive), nil, &result)
	if err == nil {
		err = validateLocalRunnerInstance(result, result.ID)
		if err == nil && (result.ID == "" || result.State != runstate.LocalRunnerActive) {
			err = &apierr.Error{Code: apierr.ProtocolError, Message: "controller returned an inactive local runner"}
		}
	}
	return result, err
}
