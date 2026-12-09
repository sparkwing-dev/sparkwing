package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const stopPoll = 25 * time.Millisecond

func Stop(ctx context.Context, opts Options) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sock, err := wingd.SocketPath(opts.Home)
	if err != nil {
		return err
	}
	cl := &Client{sock: sock, opts: opts}
	var ack wingwire.DrainAck
	path := controllerPath + "drain"
	if opts.ForceRunner {
		path += "-force"
	} else if opts.RetireRunner {
		path += "?runner=retire"
	}
	if err := cl.apiCall(ctx, http.MethodPost, path, nil, &ack); err != nil {
		if dialMeansAbsent(err) {
			return ErrNoDaemon
		}
		if opts.ForceRunner && admissionNotFound(err) {
			return &apierr.Error{Code: hosterr.Unavailable, Message: "the running local controller predates daemon stop --force", Hint: "Use sparkwing daemon stop to drain held work, or sparkwing daemon restart --force to load the installed controller and then retry."}
		}
		var failure *apierr.Error
		if errors.As(err, &failure) && failure.Code == hosterr.Unavailable {
			return failure
		}
		return fmt.Errorf("wingd/client: stop daemon: drain not acknowledged: %w", err)
	}
	if ack.HoldersRemaining < 0 {
		return fmt.Errorf("wingd/client: invalid drain acknowledgement")
	}
	if err := waitSocketQuiet(ctx, sock, opts.dialTimeout()); err != nil {
		return err
	}
	return waitLockFree(ctx, opts.Home)
}

func waitSocketQuiet(ctx context.Context, sock string, timeout time.Duration) error {
	for {
		nc, err := dial(ctx, sock, timeout)
		if err != nil {
			return nil
		}
		_ = nc.Close()
		if err := sleep(ctx, stopPoll); err != nil {
			return fmt.Errorf("wingd/client: daemon on %s did not exit after draining: %w", sock, err)
		}
	}
}

func waitLockFree(ctx context.Context, home string) error {
	for {
		held, err := wingd.LockHeld(home)
		if err != nil {
			return fmt.Errorf("wingd/client: stop daemon: %w", err)
		}
		if !held {
			return nil
		}
		if err := sleep(ctx, stopPoll); err != nil {
			return fmt.Errorf("wingd/client: daemon for home %s still held its election lock after draining: %w", home, err)
		}
	}
}
