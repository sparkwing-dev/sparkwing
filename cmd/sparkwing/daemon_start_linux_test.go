//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

func TestDaemonStartStartsTheResolvedHomeOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a detached local controller and runner; run without -short")
	}
	testhome.Set(t, testhome.TempDir(t))
	t.Setenv("XDG_CONFIG_HOME", testhome.TempDir(t))
	home := testhome.TempDir(t)
	t.Setenv("SPARKWING_HOME", home)
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(home, "secrets.key"))
	config := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(config, []byte("dashboard: {address: '127.0.0.1:0'}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPARKWING_CONFIG", config)
	offlineStopDaemon(t, home)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	var first daemonLifecycleResult
	for attempt, wantStarted := range []bool{true, false} {
		var out bytes.Buffer
		if err := runDaemonLifecycleCommandArgs(ctx, []string{"start", "-o", "json"}, &out, resolveLocalServices); err != nil {
			t.Fatalf("daemon start %d: %v", attempt+1, err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(out.Bytes(), &fields); err != nil || fields["started"] == nil {
			t.Fatalf("daemon start %d did not report started: %v\n%s", attempt+1, err, out.Bytes())
		}
		var result daemonLifecycleResult
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatalf("daemon start %d output: %v\n%s", attempt+1, err, out.Bytes())
		}
		if result.State != "running" || result.Started != wantStarted || result.Home != home || result.HomeSource != "SPARKWING_HOME" {
			t.Fatalf("daemon start %d = %s", attempt+1, out.Bytes())
		}
		if attempt == 0 {
			first = result
		} else if result.PID != first.PID {
			t.Fatalf("a second daemon start replaced the controller: pid %d, then %d", first.PID, result.PID)
		}
	}
	if status, err := wingdclient.QueryLocalController(ctx, home); err != nil || !status.Running || status.PID != first.PID {
		t.Fatalf("the started controller does not answer: %+v, %v", status, err)
	}
}
