package wingd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/apierrhttp"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// ServeAPI carries verified transport identity to the shared route authorizer.
func ServeAPI(ctx context.Context, listener net.Listener, s localhostwire.LocalHTTP) error {
	if listener == nil {
		return errors.New("wingd: controller HTTP requires a listener")
	}
	return serveLocalHTTP(ctx, localAPIListener{listener}, s.API, func(ctx context.Context, connection net.Conn) context.Context {
		return context.WithValue(localhostwire.WithLocalSocketPeer(ctx, connection.(authenticatedAPIConn).PeerIdentity()), socketPeerContextKey{}, true)
	}, nil, 0, nil)
}

type localAPIListener struct{ net.Listener }

func (l localAPIListener) Accept() (net.Conn, error) {
	connection, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	peer, ok := connection.(authenticatedAPIConn)
	if ok {
		owner, ownerErr := controllerPeerIdentity()
		if ownerErr != nil {
			err = ownerErr
		} else {
			_, err = LocalSubject(peer.PeerIdentity(), owner)
		}
	}
	if !ok || err != nil {
		connection.Close()
		return nil, errors.New("wingd: controller HTTP requires a verified local peer")
	}
	return connection, nil
}

type localHTTPConnections struct {
	net.Listener
	hijacked *sync.Map
	observe  func(int)
}

func (l localHTTPConnections) Accept() (net.Conn, error) {
	connection, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if l.observe != nil {
		l.observe(1)
	}
	return &localHTTPConn{Conn: connection, hijacked: l.hijacked, observe: l.observe}, nil
}

type localHTTPConn struct {
	net.Conn
	hijacked *sync.Map
	observe  func(int)
	once     sync.Once
	err      error
}

func (c *localHTTPConn) Close() error {
	c.once.Do(func() {
		c.err = c.Conn.Close()
		c.hijacked.Delete(c)
		if c.observe != nil {
			c.observe(-1)
		}
	})
	return c.err
}

func (c *localHTTPConn) PeerIdentity() localhostwire.LocalPeerIdentity {
	if peer, ok := c.Conn.(authenticatedAPIConn); ok {
		return peer.PeerIdentity()
	}
	return localhostwire.LocalPeerIdentity{}
}

// ServeLocalHTTP cancels and joins handlers and connections before returning.
func ServeLocalHTTP(ctx context.Context, listener net.Listener, handler http.Handler, connectionContext func(context.Context, net.Conn) context.Context, observe func(int)) error {
	return serveLocalHTTP(ctx, listener, handler, connectionContext, observe, 15*time.Second, nil)
}

func serveLocalHTTP(ctx context.Context, listener net.Listener, handler http.Handler, connectionContext func(context.Context, net.Conn) context.Context, observe func(int), readTimeout time.Duration, stateChanged func(net.Conn, http.ConnState)) error {
	if listener == nil || handler == nil {
		return errors.New("wingd: controller HTTP requires a listener and shared handler")
	}
	// safety: a handler cut short by this stop reads ErrStoppedRetryable as its cause, so its client retries the
	// successor, while a client that hung up still cancels only its own request with a plain cause.
	parent := ctx
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(parent))
	stop := func() { cancel(apierrhttp.ErrStoppedRetryable) }
	defer stop()
	if deadline, ok := parent.Deadline(); ok {
		var stopAtDeadline context.CancelFunc
		ctx, stopAtDeadline = context.WithDeadlineCause(ctx, deadline, apierrhttp.ErrStoppedRetryable)
		defer stopAtDeadline()
	}
	defer context.AfterFunc(parent, stop)()
	if parent.Err() != nil {
		stop()
	}
	var connections, handlers sync.WaitGroup
	var hijacked sync.Map
	server := &http.Server{
		ReadTimeout:       readTimeout,
		ReadHeaderTimeout: readTimeout,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ConnContext:       connectionContext,
		ConnState: func(connection net.Conn, state http.ConnState) {
			if stateChanged != nil {
				stateChanged(connection, state)
			}
			switch state {
			case http.StateNew:
				connections.Add(1)
			case http.StateClosed:
				connections.Done()
			case http.StateHijacked:
				hijacked.Store(connection, struct{}{})
				connections.Done()
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handlers.Add(1)
			defer handlers.Done()
			handler.ServeHTTP(w, r)
		}),
	}
	shutdown := make(chan error, 1)
	go func() {
		<-ctx.Done()
		drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiDrainWindow)
		defer cancel()
		shutdown <- server.Shutdown(drain)
	}()
	err := server.Serve(localHTTPConnections{Listener: listener, hijacked: &hijacked, observe: observe})
	stop()
	drainErr := <-shutdown
	closeErr := server.Close()
	connections.Wait()
	// safety: http.Server leaves hijacked connections open during shutdown.
	hijacked.Range(func(connection, _ any) bool { connection.(net.Conn).Close(); return true })
	handlers.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(err, drainErr, closeErr)
}

type socketPeerContextKey struct{}

func socketPeerSubject(ctx context.Context, route string, controller func() (localhostwire.LocalPeerIdentity, error)) (localhostwire.LocalPeerIdentity, string, *apierr.Error) {
	peer, known := localhostwire.LocalPeer(ctx)
	if verified, _ := ctx.Value(socketPeerContextKey{}).(bool); !verified || !known {
		return peer, "", &apierr.Error{Code: hosterr.Unauthenticated, Message: route + " requires a verified local socket peer"}
	}
	owner, err := controller()
	if err != nil {
		return peer, "", &apierr.Error{Code: hosterr.Internal, Message: fmt.Sprintf("read the controller's own account: %v", err)}
	}
	subject, err := LocalSubject(peer, owner)
	if err != nil {
		return peer, "", &apierr.Error{Code: hosterr.Forbidden, Message: err.Error()}
	}
	return peer, subject, nil
}
