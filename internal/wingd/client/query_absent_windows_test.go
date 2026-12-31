//go:build windows

package client

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestQueryReportsNoDaemonForFreshWindowsHome(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Query(ctx, Options{Home: t.TempDir()}); !errors.Is(err, ErrNoDaemon) {
		t.Fatalf("queue query without a daemon = %v, want ErrNoDaemon", err)
	}
}
