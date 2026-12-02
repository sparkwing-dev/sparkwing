package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const controllerPath = "/api/v1/local/controller/"

// AwaitLocalController observes home's controller without starting one. While
// another process starts it or a predecessor still holds the election lock, it
// waits for the socket to answer, for at most the predecessor wait a starting
// client allows. It returns ErrNoDaemon only when no controller runs and none
// is on its way, and refuses at once when the controller answers that it is stopping.
func AwaitLocalController(ctx context.Context, home string) (wingd.LocalStatus, error) {
	budget := Options{}.predecessorWaitTimeout()
	deadline := time.Now().Add(budget)
	pace := newRetryCapped("wait for starting controller", 0, electionPaceMax)
	for {
		status, err := QueryLocalController(ctx, home)
		if err == nil && status.Stopping && !status.Running {
			return status, &apierr.Error{
				Code: hosterr.Unavailable, Message: fmt.Sprintf("the local controller for home %s is stopping", home),
				Hint: "A stop waits for the local runner to finish held work. Run `sparkwing daemon status` until it reports stopped, then `sparkwing daemon start`.",
			}
		}
		if err == nil && status.Running || err != nil && !errors.Is(err, ErrNoDaemon) {
			return status, err
		}
		pending, perr := wingd.StartPending(home)
		if perr != nil {
			return status, perr
		}
		if !pending {
			return status, err
		}
		if !time.Now().Before(deadline) {
			return status, &apierr.Error{
				Code:    hosterr.Unavailable,
				Message: fmt.Sprintf("a controller start for home %s is in progress but did not answer within %s", home, budget),
				Hint:    "Run `sparkwing daemon status` to see whether it came up; `sparkwing doctor` reports a controller that holds its lock without answering.",
			}
		}
		if werr := pace.wait(ctx, ErrNoDaemon); werr != nil {
			return status, fmt.Errorf("the local controller for home %s is still starting: %w", home, werr)
		}
	}
}

// QueryLocalController observes the elected owner without starting a process.
func QueryLocalController(ctx context.Context, home string) (wingd.LocalStatus, error) {
	sock, err := wingd.SocketPath(home)
	if err != nil {
		return wingd.LocalStatus{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cl := &Client{sock: sock}
	var status wingd.LocalStatus
	if err := cl.apiCall(ctx, http.MethodGet, controllerPath+"status", nil, &status); err != nil {
		if errors.Is(err, context.Canceled) {
			return status, err
		}
		if dialMeansAbsent(err) {
			return status, ErrNoDaemon
		}
		return status, probeFault(sock, "local controller", true, err)
	}
	if status.PID <= 0 || status.Version == "" || status.Activity.Runs < 0 || status.Activity.QueuedTriggers < 0 || status.Activity.HeldLeases < 0 || status.Activity.DashboardConnections < 0 {
		return wingd.LocalStatus{}, errors.New("wingd/client: invalid local controller status")
	}
	return status, nil
}
