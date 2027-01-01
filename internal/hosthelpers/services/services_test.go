package services

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
)

func requireDocker(t *testing.T) {
	t.Helper()
	testenv.Tool(t, "docker")
	ctx, cancel := context.WithTimeout(helperContext(t), 5*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").Run(); err != nil {
		testenv.Unavailable(t, "docker daemon not reachable; skipping container smoke test")
	}
}

func containerRunning(ctx context.Context, name string) (bool, error) {
	out, err := exec.CommandContext(ctx, "docker", "ps", "--filter", "name=^"+name+"$", "--format", "{{.Names}}").Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == name, nil
}

func testServiceName(t *testing.T) string {
	t.Helper()
	suffix, err := randomSuffix()
	if err != nil {
		t.Fatal(err)
	}
	return "services-test-" + sanitize(t.Name()) + "-" + suffix
}

func captureRunningService(t *testing.T, parent context.Context, name string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	running, err := containerRunning(ctx, name)
	if err != nil || !running {
		t.Fatalf("owned container %s is not running: %v", name, err)
	}
	return name
}

func forceRemove(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "docker", "rm", "-f", name).Run()
}

func assertContainerStopped(t *testing.T, name, cause string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	running, err := containerRunning(ctx, name)
	if err != nil {
		forceRemove(name)
		t.Fatalf("inspect container %s after %s: %v", name, cause, err)
	}
	if running {
		forceRemove(name)
		t.Fatalf("container %s still running after %s returned", name, cause)
	}
}

func TestDeriveName(t *testing.T) {
	cases := []struct {
		image string
		want  string
	}{
		{"postgres:15", "postgres"},
		{"postgres:15-alpine", "postgres"},
		{"redis:7", "redis"},
		{"ghcr.io/owner/repo:v1.2.3", "repo"},
		{"localhost:5000/my-svc:latest", "my-svc"},
		{"alpine", "alpine"},
		{"alpine@sha256:abcdef", "alpine"},
		{"registry.example.com/team/name:tag@sha256:deadbeef", "name"},
	}
	for _, c := range cases {
		t.Run(c.image, func(t *testing.T) {
			got := deriveName(c.image)
			if got != c.want {
				t.Fatalf("deriveName(%q) = %q, want %q", c.image, got, c.want)
			}
		})
	}
}

func TestStart_Empty(t *testing.T) {
	for _, services := range [][]Service{nil, {}} {
		addrs, err := Start(helperContext(t), services)
		if err != nil || addrs != nil {
			t.Fatalf("Start(%#v) = %v, %v; want nothing started", services, addrs, err)
		}
	}
}

func TestStart_DockerMissing(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker already missing; the real-docker path can't test this branch either")
	}

	t.Setenv("PATH", t.TempDir())

	_, err := Start(helperContext(t), []Service{{Image: "alpine:latest"}})

	if !errors.Is(err, ErrDockerUnavailable) {
		t.Fatalf("err = %v, want ErrDockerUnavailable", err)
	}
}

func TestStart_StopRemovesTheContainer(t *testing.T) {
	requireDocker(t)

	svc := Service{
		Name:     testServiceName(t),
		Image:    "nginx:alpine",
		ReadyCmd: "wget -q -O /dev/null http://localhost/ || true",
	}

	ctx := helperContext(t)
	addrs, err := Start(ctx, []Service{svc})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = Stop(context.WithoutCancel(ctx), addrs) }()
	name := captureRunningService(t, ctx, svc.Name)
	if err := Stop(ctx, addrs); err != nil {
		forceRemove(name)
		t.Fatalf("Stop: %v", err)
	}
	assertContainerStopped(t, name, "Stop")
}

func TestStart_ReadyCmdSucceeds(t *testing.T) {
	requireDocker(t)

	svc := Service{
		Image:        "nginx:alpine",
		ReadyCmd:     "wget -q -O /dev/null http://localhost/",
		ReadyTimeout: 15 * time.Second,
	}
	ctx, cancel := context.WithTimeout(helperContext(t), 20*time.Second)
	defer cancel()
	addrs, err := Start(ctx, []Service{svc})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := Stop(context.WithoutCancel(ctx), addrs); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestStart_ReadyCmdTimesOut(t *testing.T) {
	requireDocker(t)

	svc := Service{
		Image:        "nginx:alpine",
		ReadyCmd:     "false",
		ReadyTimeout: 1 * time.Second,
	}
	_, err := Start(helperContext(t), []Service{svc})
	if err == nil {
		t.Fatalf("expected readiness timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("error %q does not mention readiness", err)
	}
}

func TestStart_ConcurrentNoCollision(t *testing.T) {
	requireDocker(t)

	svc := Service{
		Image:    "nginx:alpine",
		ReadyCmd: "wget -q -O /dev/null http://localhost/",
	}

	ctx := helperContext(t)
	var wg sync.WaitGroup
	var started [2][]Addr
	var errs [2]error
	for i := range started {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started[i], errs[i] = Start(ctx, []Service{svc})
		}()
	}
	wg.Wait()
	for i := range started {
		defer func() { _ = Stop(context.WithoutCancel(ctx), started[i]) }()
	}
	for _, err := range errs {
		if err != nil {
			t.Fatalf("concurrent Start: %v", err)
		}
	}
}

func TestCleanupFixturesDoNotRemoveUnrelatedContainers(t *testing.T) {
	stubDir := t.TempDir()
	state := t.TempDir()
	t.Setenv("SERVICE_TEST_STATE", state)
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	stub := `#!/bin/sh
set -eu
case "$1" in
version) exit 0 ;;
run)
  shift
  while [ "$1" != "--name" ]; do shift; done
  printf '%s' "$2" > "$SERVICE_TEST_STATE/owned"
  ;;
exec) exit 0 ;;
ps)
  filter=""
  shift
  while [ "$#" -gt 0 ]; do
    if [ "$1" = "--filter" ]; then filter="$2"; shift; fi
    shift
  done
  if [ -z "$filter" ] || [ "$filter" = 'name=^nginx-unrelated$' ]; then
    printf '%s\n' nginx-unrelated
  fi
  if [ -f "$SERVICE_TEST_STATE/owned" ]; then
    owned=$(cat "$SERVICE_TEST_STATE/owned")
    if [ -z "$filter" ] || [ "$filter" = "name=^$owned\$" ]; then
      printf '%s\n' "$owned"
    fi
  fi
  ;;
rm)
  if [ "$3" = nginx-unrelated ]; then
    touch "$SERVICE_TEST_STATE/unrelated-removed"
  elif [ -f "$SERVICE_TEST_STATE/owned" ] && [ "$3" = "$(cat "$SERVICE_TEST_STATE/owned")" ]; then
    rm "$SERVICE_TEST_STATE/owned"
  fi
  ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(stubDir, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func(*testing.T){
		"stop":  TestStart_StopRemovesTheContainer,
		"ready": TestStart_ReadyCmdSucceeds,
	} {
		t.Run(name, run)
	}
	if _, err := os.Stat(filepath.Join(state, "unrelated-removed")); !os.IsNotExist(err) {
		t.Fatalf("fixture removed an unrelated container: %v", err)
	}
}
