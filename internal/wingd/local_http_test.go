package wingd

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/apierrhttp"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
)

type localHTTPListener struct {
	connections chan net.Conn
	closed      chan struct{}
	once        sync.Once
}

func (l *localHTTPListener) Accept() (net.Conn, error) {
	select {
	case connection := <-l.connections:
		return connection, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *localHTTPListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (*localHTTPListener) Addr() net.Addr { return &net.UnixAddr{Name: "api.sock", Net: "unix"} }

type localHTTPConnection struct {
	net.Conn
	peer localhostwire.LocalPeerIdentity
}

func (c localHTTPConnection) PeerIdentity() localhostwire.LocalPeerIdentity { return c.peer }

func TestLocalHTTPPropagatesVerifiedIdentityAndJoinsRequests(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	owner, err := controllerPeerIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if owner.UID == nil {
		t.Skip("Unix UID check")
	}
	uid := *owner.UID
	listener := &localHTTPListener{connections: make(chan net.Conn, 1), closed: make(chan struct{})}
	client, server := net.Pipe()
	defer client.Close()
	listener.connections <- localHTTPConnection{Conn: server, peer: localhostwire.LocalPeerIdentity{GOOS: owner.GOOS, UID: &uid}}
	entered, stopped := make(chan struct{}), make(chan struct{})
	services := localhostwire.LocalHTTP{API: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, ok := localhostwire.LocalPeer(r.Context())
		if !ok || peer.GOOS != owner.GOOS || peer.UID == nil || *peer.UID != uid {
			t.Error("request lost verified connection identity")
		}
		*peer.UID = 456
		if again, _ := localhostwire.LocalPeer(r.Context()); *again.UID != uid {
			t.Error("request changed connection identity")
		}
		if got, ok := r.Context().Deadline(); !ok || !got.Equal(deadline) {
			t.Errorf("request deadline %v %v, want the server's %v", got, ok, deadline)
		}
		close(entered)
		<-r.Context().Done()
		if cause := context.Cause(r.Context()); !errors.Is(cause, apierrhttp.ErrStoppedRetryable) {
			t.Errorf("stopped request cause %v, want a retryable stop", cause)
		}
		close(stopped)
	})}
	done := make(chan error, 1)
	go func() { done <- ServeAPI(ctx, listener, services) }()
	if _, err := io.WriteString(client, "GET /api/v1/runs HTTP/1.1\r\nHost: private\r\nX-Peer-UID: 999\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel()
	readDone := make(chan error, 1)
	go func() {
		response, err := http.ReadResponse(bufio.NewReader(client), nil)
		if response != nil {
			response.Body.Close()
		}
		readDone <- err
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-readDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("HTTP service returned before its handler")
	}
}

func TestLocalHTTPRefusesUnverifiedConnections(t *testing.T) {
	listener := &localHTTPListener{connections: make(chan net.Conn, 1), closed: make(chan struct{})}
	client, server := net.Pipe()
	defer client.Close()
	listener.connections <- server
	services := localhostwire.LocalHTTP{API: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("served unverified connection") })}
	if err := ServeAPI(t.Context(), listener, services); err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("unverified transport: %v", err)
	}
	if _, ok := localhostwire.LocalPeer(t.Context()); ok {
		t.Fatal("ambient context manufactured a peer")
	}
}

func TestLocalHTTPJoinsHijackedHandlers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		owner, err := controllerPeerIdentity()
		if err != nil {
			t.Fatal(err)
		}
		if owner.UID == nil {
			t.Skip("Unix UID check")
		}
		uid := *owner.UID
		listener := &localHTTPListener{connections: make(chan net.Conn, 1), closed: make(chan struct{})}
		client, server := net.Pipe()
		defer client.Close()
		listener.connections <- localHTTPConnection{Conn: server, peer: localhostwire.LocalPeerIdentity{GOOS: owner.GOOS, UID: &uid}}
		entered, exited := make(chan struct{}), make(chan struct{})
		services := localhostwire.LocalHTTP{API: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			connection, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			close(entered)
			if _, err := connection.Read(make([]byte, 1)); err == nil {
				t.Error("hijacked connection survived shutdown")
			}
			close(exited)
		})}
		done := make(chan error, 1)
		go func() { done <- ServeAPI(ctx, listener, services) }()
		if _, err := io.WriteString(client, "GET /api/v1/runs HTTP/1.1\r\nHost: private\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		<-entered
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		select {
		case <-exited:
		default:
			t.Fatal("hijacked handler outlived its HTTP service")
		}
	})
}

func FuzzLocalHTTPIdentity(f *testing.F) {
	f.Add("local:0")
	f.Add("X-Peer-SID: forged")
	f.Fuzz(func(t *testing.T, asserted string) {
		owner, err := controllerPeerIdentity()
		if err != nil {
			t.Fatal(err)
		}
		if owner.UID == nil {
			t.Skip("Unix UID check")
		}
		uid := *owner.UID
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		listener := &localHTTPListener{connections: make(chan net.Conn, 1), closed: make(chan struct{})}
		client, server := net.Pipe()
		defer client.Close()
		listener.connections <- localHTTPConnection{Conn: server, peer: localhostwire.LocalPeerIdentity{GOOS: owner.GOOS, UID: &uid}}
		services := localhostwire.LocalHTTP{API: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer, ok := localhostwire.LocalPeer(r.Context())
			if !ok || peer.UID == nil || *peer.UID != uid || peer.SID != "" {
				t.Error("HTTP input selected the peer identity")
			}
			w.WriteHeader(http.StatusNoContent)
		})}
		done := make(chan error, 1)
		go func() { done <- ServeAPI(ctx, listener, services) }()
		if _, err := fmt.Fprintf(client, "GET /api/v1/runs HTTP/1.1\r\nHost: private\r\nX-Peer-Identity: %s\r\nConnection: close\r\n\r\n", base64.RawStdEncoding.EncodeToString([]byte(asserted))); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("status %d", response.StatusCode)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestLocalHTTPRefusesForeignVerifiedPeer(t *testing.T) {
	owner, err := controllerPeerIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if owner.UID == nil {
		t.Skip("Unix UID check")
	}
	foreign := *owner.UID + 1
	peer := localhostwire.LocalPeerIdentity{GOOS: owner.GOOS, UID: &foreign}
	listener := &localHTTPListener{connections: make(chan net.Conn, 1), closed: make(chan struct{})}
	client, server := net.Pipe()
	defer client.Close()
	listener.connections <- localHTTPConnection{Conn: server, peer: peer}
	if conn, err := (localAPIListener{listener}).Accept(); err == nil {
		conn.Close()
		t.Fatal("foreign verified peer passed local controller ownership")
	}
}
