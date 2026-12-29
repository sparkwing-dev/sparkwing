//go:build linux || darwin

package main

import (
	"context"
	"time"
)

func pollLocalRunner(ctx context.Context, condition func() bool) error {
	for !condition() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		// sleepcheck:external-boundary real runner processes, services and socket state need a paced poll
		case <-time.After(20 * time.Millisecond):
		}
	}
	return nil
}
