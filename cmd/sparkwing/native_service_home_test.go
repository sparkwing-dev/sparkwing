package main

import (
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

func TestNativeServiceHomeIgnoresCallerHomeForLaunchd(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	previous := serviceAccountHome
	serviceAccountHome = currentAccountHome
	t.Cleanup(func() { serviceAccountHome = previous })
	private := t.TempDir()
	t.Setenv("HOME", private)
	for _, goos := range []string{"linux", "darwin"} {
		got, err := nativeServiceHome(goos, private)
		want := private
		if goos == "darwin" {
			want = account.HomeDir
		}
		if err != nil || got != want {
			t.Fatalf("%s home = %q, %v; want %q", goos, got, err, want)
		}
	}
}

func TestServiceHostStaysInsideThePrivateTestHome(t *testing.T) {
	private := t.TempDir()
	testhome.Set(t, private)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(private, "config"))
	host, err := localServiceHost(filepath.Join(private, "state"))
	if err != nil {
		t.Fatal(err)
	}
	for name, directory := range map[string]string{
		"launchd agents": crontimer.AgentDir(host),
		"systemd units":  crontimer.UnitDir(host),
	} {
		if !strings.HasPrefix(directory, private+string(filepath.Separator)) {
			t.Errorf("%s directory = %s, outside the test home %s", name, directory, private)
		}
	}
}
