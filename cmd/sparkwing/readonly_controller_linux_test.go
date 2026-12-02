//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

func TestReadOnlyCommandsLeaveAnEmptyHomeWithoutAController(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	t.Setenv("XDG_CONFIG_HOME", testhome.TempDir(t))
	t.Setenv("SPARKWING_CONFIG", filepath.Join(testhome.TempDir(t), "missing.yaml"))
	home := testhome.TempDir(t)
	t.Setenv("SPARKWING_HOME", home)
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(home, "secrets.key"))
	offlineStopDaemon(t, home)
	for _, args := range [][]string{
		{"queue", "list"},
		{"runs", "list"},
		{"runs", "status", "--run", "1"},
		{"runs", "logs", "--run", "1"},
		{"runs", "stats"},
		{"runs", "approvals", "list"},
		{"operator", "limits", "show"},
		{"operator", "warm-capacity", "show"},
		{"operator", "object-store", "status"},
		{"runners", "list"},
		{"schedules", "list"},
		{"secrets", "list"},
	} {
		err := runSparkwing(append(args, "-o", "json"))
		if err == nil || !strings.Contains(err.Error(), "no local controller is running for home "+home) || exitCodeFor(err) == 0 {
			t.Errorf("%s: want a nonzero refusal naming the stopped home, got %v", strings.Join(args, " "), err)
		}
	}
	if _, err := buildFleet("", connectorFor("sparkwing repos list")); err != nil {
		t.Errorf("repos list needed a controller for its local fleet: %v", err)
	}
	var out bytes.Buffer
	if err := runDoctorCommandArgs(t.Context(), []string{"-o", "json"}, &out, doctorDependencies{
		version: installedVersion(), local: resolveLocalServices, sweep: sweepDoctorSessions,
		machine: func(context.Context) doctorReport { return doctorReport{} },
	}); err != nil {
		t.Fatalf("doctor against a stopped home: %v", err)
	}
	var report doctorReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Findings) != 1 || report.Findings[0].Code != "local_controller_stopped" {
		t.Fatalf("doctor did not report the stopped controller: %s, %v", out.Bytes(), err)
	}
	if status, err := wingdclient.QueryLocalController(t.Context(), home); !errors.Is(err, wingdclient.ErrNoDaemon) {
		t.Fatalf("a read-only command started a controller: %+v, %v", status, err)
	}
	socket, err := wingd.APISocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a read-only command left a controller socket at %s: %v", socket, err)
	}
	if pids := processesNaming(t, home); len(pids) > 0 {
		t.Fatalf("a read-only command left processes for %s: %v", home, pids)
	}
}

func processesNaming(t *testing.T, home string) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var pids []string
	for _, entry := range entries {
		command, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err == nil && bytes.Contains(command, []byte(home)) {
			pids = append(pids, entry.Name())
		}
	}
	return pids
}
