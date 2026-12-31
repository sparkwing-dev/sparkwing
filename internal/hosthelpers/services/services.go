// Package services is the sparkwing SDK's sidecar-container helper:
// start sidecars for a function, wait for readiness, and clean up services
// whose startup succeeded on return, error, panic, or context cancellation.
// Declared ports bind to 127.0.0.1. Services without a port use host networking.
//
// Leaf package: does not import sparkwing/ proper. Shell-outs are
// context-aware.
package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	sdkserve "github.com/sparkwing-dev/sparkwing/sparkwing/runtime"

	helperruntime "github.com/sparkwing-dev/sparkwing/internal/hosthelpers/runtime"

	"github.com/sparkwing-dev/sparkwing/internal/hosthelpers/docker"
)

// ErrDockerUnavailable is returned when the `docker` binary is not on
// PATH. Re-exported from the sibling sparkwing/docker package so
// callers can errors.Is-check one sentinel regardless of helper.
var ErrDockerUnavailable = docker.ErrDockerUnavailable

// DefaultReadyTimeout is used when a Service leaves ReadyTimeout zero.
const DefaultReadyTimeout = 30 * time.Second

// AutoPort publishes a service on a host port the operating system reports free.
const AutoPort = -1

const readyPollInterval = 500 * time.Millisecond

const fallbackReadyWait = 2 * time.Second

// Service describes a sidecar container started with docker run -d. A
// declared Port is published on 127.0.0.1 for host-side tests. Without
// a Port, the container uses host networking, which requires Linux.
type Service struct {
	// Image is the fully-qualified image reference, e.g. "postgres:15-alpine".
	// Required.
	Image string `json:"image"`
	// Name is the container name. Optional; derived from the image's
	// last path segment plus a short random suffix to prevent
	// collisions when the same pipeline runs concurrently.
	Name string `json:"name"`
	// Port is the container port the service listens on. When zero, the
	// container uses host networking (Linux only).
	Port int `json:"port"`
	// HostPort is the host port on 127.0.0.1 that Port is published on. Zero
	// publishes Port itself; AutoPort takes a free one, which only
	// [Addr] reports back.
	HostPort int `json:"hostPort"`
	// Env is the set of environment variables to pass to the container.
	Env map[string]string `json:"env"`
	// ReadyCmd is a shell command run inside the container via
	// `docker exec`. The service is ready when this exits 0. If
	// empty, Start falls back to a fixed 2s sleep.
	ReadyCmd string `json:"readyCmd"`
	// ReadyTimeout bounds how long Start will wait for ReadyCmd
	// to succeed. Zero means DefaultReadyTimeout (30s).
	ReadyTimeout time.Duration `json:"readyTimeout"`
}

// Addr is where one service ended up, in the order the services were given.
type Addr struct {
	CleanupID string `json:"cleanup_id,omitempty"`
	Name      string `json:"name"`
	// HostPort is zero for a service using host networking.
	HostPort int `json:"hostPort"`
}

// Start creates sidecars owned by the requesting process.
func Start(ctx context.Context, services []Service) (addrs []Addr, err error) {
	sdkserve.RequireExecution(ctx, "services.Start")
	if len(services) == 0 {
		return nil, nil
	}
	if _, err := helperruntime.LookPath(ctx, "docker"); err != nil {
		return nil, ErrDockerUnavailable
	}
	resolved := make([]Service, len(services))
	copy(resolved, services)
	for i := range resolved {
		if resolved[i].Name == "" {
			suffix, err := randomSuffix()
			if err != nil {
				return nil, fmt.Errorf("services: random suffix: %w", err)
			}
			resolved[i].Name = deriveName(resolved[i].Image) + "-" + suffix
		}
	}

	release, err := resolveHostPorts(resolved)
	if err != nil {
		return nil, err
	}
	defer release()

	addrs = make([]Addr, len(resolved))
	for i := range resolved {
		addrs[i] = Addr{Name: resolved[i].Name, HostPort: publishedPort(resolved[i])}
	}

	// safety: docker binds the host port, so every probe closes before the first
	// container starts; holding one past this point makes docker fail that bind.
	release()

	owned := addrs
	defer func() {
		if err != nil {
			_ = Stop(context.WithoutCancel(ctx), owned) //nolint:errcheck // Keep the startup error; host cleanup retries failed removals.
		}
	}()
	for i := range resolved {
		svc := &resolved[i]
		args := []string{"run", "-d", "--name", svc.Name}
		if svc.Port > 0 {
			// hack: bind to 127.0.0.1 so Docker Desktop (macOS/Windows) containers are reachable from the host.
			args = append(args, "-p", fmt.Sprintf("127.0.0.1:%d:%d", publishedPort(*svc), svc.Port))
		} else {
			// hack: no port declared; host networking only works on Linux.
			args = append(args, "--network=host")
		}
		for k, v := range svc.Env {
			args = append(args, "-e", k+"="+v)
		}
		args = append(args, svc.Image)
		if err := runDocker(ctx, args...); err != nil {
			return nil, fmt.Errorf("services: start %s (%s): %w", svc.Name, svc.Image, err)
		}
		id, registerErr := helperruntime.Register(ctx, []string{"docker", "rm", "-f", svc.Name}, "service "+svc.Image)
		if registerErr != nil {
			return nil, registerErr
		}
		addrs[i].CleanupID = id
	}

	for i := range resolved {
		svc := &resolved[i]
		if err := waitReady(ctx, svc); err != nil {
			return nil, fmt.Errorf("services: %s not ready: %w", svc.Name, err)
		}
	}
	return addrs, nil
}

// Stop joins container removal and releases the host's cleanup records.
func Stop(ctx context.Context, addrs []Addr) error {
	var errs []error
	for _, addr := range addrs {
		if addr.CleanupID == "" {
			continue
		}
		if err := helperruntime.Release(ctx, addr.CleanupID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func publishedPort(svc Service) int {
	if svc.Port <= 0 {
		return 0
	}
	if svc.HostPort != 0 {
		return svc.HostPort
	}
	return svc.Port
}

// safety: each probe listener stays open until every port is chosen, so two
// services in one call cannot be handed the same port.
func resolveHostPorts(services []Service) (func(), error) {
	var probes []io.Closer
	release := func() {
		for _, probe := range probes {
			_ = probe.Close()
		}
		probes = nil
	}
	for i := range services {
		if services[i].HostPort != AutoPort {
			continue
		}
		if services[i].Port <= 0 {
			release()
			return nil, fmt.Errorf("services: %s asks for a host port without declaring a container Port", services[i].Name)
		}
		probe, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			release()
			return nil, fmt.Errorf("services: reserve a host port for %s: %w", services[i].Name, err)
		}
		probes = append(probes, probe)
		addr, ok := probe.Addr().(*net.TCPAddr)
		if !ok {
			release()
			return nil, fmt.Errorf("services: reserve a host port for %s: listener reported %T", services[i].Name, probe.Addr())
		}
		services[i].HostPort = addr.Port
	}
	return release, nil
}

func waitReady(ctx context.Context, svc *Service) error {
	if svc.ReadyCmd == "" {
		timer := time.NewTimer(fallbackReadyWait)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	timeout := svc.ReadyTimeout
	if timeout <= 0 {
		timeout = DefaultReadyTimeout
	}

	deadline := time.Now().Add(timeout)
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, readyPollInterval+time.Second)
		err := runDocker(attemptCtx, "exec", svc.Name, "sh", "-c", svc.ReadyCmd)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("ready command did not succeed within %s: %w", timeout, err)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(readyPollInterval):
		}
	}
}

func deriveName(image string) string {
	name := image
	if i := strings.Index(name, "@"); i >= 0 {
		name = name[:i]
	}
	// hack: LastIndex so "registry:port/image:tag" only strips the image tag, not the registry port.
	if i := strings.LastIndex(name, ":"); i >= 0 {
		if slash := strings.LastIndex(name, "/"); slash < 0 || i > slash {
			name = name[:i]
		}
	}
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = sanitize(name)
	if name == "" {
		name = "service"
	}
	return name
}

func sanitize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '_', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

func randomSuffix() (string, error) {
	var buf [3]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func runDocker(ctx context.Context, args ...string) error {
	cmd := helperruntime.Command(ctx, "docker", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return fmt.Errorf("docker %s: %w", strings.Join(args, " "), err)
		}
		return fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return nil
}
