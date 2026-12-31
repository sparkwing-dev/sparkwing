package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

const probeTimeout = time.Second

// probeFault names a daemon that took the connection and then said nothing.
// A read timeout on its own reads like a flaky link, which sends an operator
// after the wrong fault: the socket is held and the process behind it has to
// be stopped before anything can serve this home again.
func probeFault(sock string, err error) error {
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w at %s: %w", errDaemonWedged, sock, err)
	}
	return fmt.Errorf("wingd/client: local controller %s: %w", sock, err)
}
