package localhostwire

import (
	"context"
	"net/http"
)

// LocalHTTP serves the shared controller handlers inside the elected local runtime.
type LocalHTTP struct {
	API, Dashboard http.Handler
	// Shell serves the dashboard's static pages to a TCP browser that holds no session.
	Shell http.Handler
}

// LocalPeerIdentity comes from the transport's kernel credentials, never request input.
type LocalPeerIdentity struct {
	GOOS string
	PID  int
	UID  *uint32
	SID  string
}

// LocalDoctorFinding makes incompatible stores, version skew and removed unit verbs actionable.
type LocalDoctorFinding struct {
	Code, Unit, Message, Hint string
}

type (
	localPeerKey         struct{}
	localSocketPeerKey   struct{}
	localBurstHistoryKey struct{}
)

// LocalPeer reads the identity verified by the local transport or dashboard login.
func LocalPeer(ctx context.Context) (LocalPeerIdentity, bool) {
	peer, ok := ctx.Value(localPeerKey{}).(LocalPeerIdentity)
	return peer.Clone(), ok
}

// WithLocalPeer attaches a verified transport identity to a request.
func WithLocalPeer(ctx context.Context, peer LocalPeerIdentity) context.Context {
	return context.WithValue(ctx, localPeerKey{}, peer.Clone())
}

// WithLocalSocketPeer records the kernel identity of a local API connection.
func WithLocalSocketPeer(ctx context.Context, peer LocalPeerIdentity) context.Context {
	return context.WithValue(WithLocalPeer(ctx, peer), localSocketPeerKey{}, true)
}

// LocalSocketPeer excludes identities carried by dashboard login sessions.
func LocalSocketPeer(ctx context.Context) (LocalPeerIdentity, bool) {
	socket, _ := ctx.Value(localSocketPeerKey{}).(bool)
	peer, ok := LocalPeer(ctx)
	return peer, socket && ok
}

// WithLocalBurstHistory enables attempt history on the daemon's private API.
func WithLocalBurstHistory(ctx context.Context) context.Context {
	return context.WithValue(ctx, localBurstHistoryKey{}, true)
}

// LocalBurstHistory reports whether the daemon has enabled its CPU burst lane.
func LocalBurstHistory(ctx context.Context) bool {
	enabled, _ := ctx.Value(localBurstHistoryKey{}).(bool)
	return enabled
}

// Clone keeps a request from mutating another request's verified UID.
func (peer LocalPeerIdentity) Clone() LocalPeerIdentity {
	if peer.UID != nil {
		uid := *peer.UID
		peer.UID = &uid
	}
	return peer
}
