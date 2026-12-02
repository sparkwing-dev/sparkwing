package controller

import (
	"context"
	"net/http"
	"strconv"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type logWake interface {
	Dialect() store.Dialect
	WatchLogs(store.Team, string) store.RunWatch
}

func requestedLogWait(r *http.Request, a capability.Authorized, q controllerwire.LogQuery) time.Duration {
	if a.Principal.Class != capability.CredentialPeer || q.Cursor == "" || q != (controllerwire.LogQuery{Cursor: q.Cursor}) {
		return 0
	}
	ms, err := strconv.ParseInt(r.Header.Get(localhostwire.LogWaitHeader), 10, 64)
	if err != nil || ms <= 0 {
		return 0
	}
	return time.Duration(min(ms, localhostwire.MaxSnapshotWait.Milliseconds())) * time.Millisecond
}

func (s *Server) readOrWaitLogPage(w http.ResponseWriter, r *http.Request, tenant *store.Tenant, reader segmentLogs, a capability.Authorized,
	q controllerwire.LogQuery, cursor *logPageCursor, principal string,
) (controllerwire.LogPage, func(), bool, error) {
	ctx := r.Context()
	wait := requestedLogWait(r, a, q)
	waker, _ := s.runWake.(logWake)
	var stop <-chan struct{}
	if wait > 0 && waker != nil && waker.Dialect() == store.DialectSQLite {
		shutdown, release, ok := s.snapshotHolds.admitCaller(tenant.Team(), principal)
		if ok {
			defer release()
			if extendResponseDeadlines(w, wait) {
				stop = shutdown
			}
		}
	}
	end := time.Now().Add(wait)
	held := false
	rescanned := false
	for {
		var watch store.RunWatch
		if stop != nil {
			watch = waker.WatchLogs(tenant.Team(), a.Target.RunID)
		}
		if watch.Logs != nil {
			if err := tenant.Reauthorize(ctx, a, http.MethodGet, "/api/v1/runs/{run}/logs"); err != nil {
				watch.Release()
				return controllerwire.LogPage{}, nil, held, err
			}
			if held {
				if _, err := tenant.ResolveRunID(ctx, a.Target.RunID); err != nil {
					watch.Release()
					return controllerwire.LogPage{}, nil, held, err
				}
			}
		}
		release, ok := s.holdLogScanSlot(w, r, principal)
		if !ok {
			watch.Release()
			return controllerwire.LogPage{}, nil, held, nil
		}
		page, err := s.readLogPage(ctx, tenant, reader, a, q, cursor)
		if err != nil {
			watch.Release()
			release()
			return page, nil, held, err
		}
		if watch.Logs == nil || page.Truncated || page.Complete || len(page.Records) > 0 || len(page.Incomplete) > 0 ||
			page.NextCursor != q.Cursor || !time.Now().Before(end) {
			watch.Release()
			return page, release, held, nil
		}
		readAt := time.Now()
		now, deadline, bounded, err := tenant.LogWatchDeadline(ctx, a.Target.RunID)
		if err != nil || !bounded {
			watch.Release()
			return page, release, held, nil
		}
		if !deadline.IsZero() && !deadline.After(now) {
			watch.Release()
			if rescanned {
				return page, release, held, nil
			}
			release()
			rescanned = true
			continue
		}
		rescanned = false
		next := end
		if expiry := a.Principal.Capability.ExpiresAt; expiry != nil && (deadline.IsZero() || expiry.Before(deadline)) {
			deadline = *expiry
		}
		if !deadline.IsZero() {
			if mapped := readAt.Add(deadline.Sub(now)); mapped.Before(next) {
				next = mapped
			}
		}
		release()
		err = waitLogPage(ctx, watch, stop, next)
		watch.Release()
		if err != nil {
			return page, nil, held, err
		}
		held = true
	}
}

func waitLogPage(ctx context.Context, watch store.RunWatch, stop <-chan struct{}, next time.Time) error {
	timer := time.NewTimer(time.Until(next))
	defer timer.Stop()
	select {
	case <-watch.Logs:
	case <-watch.Run:
	case <-watch.Authority:
	case <-timer.C:
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-stop:
		return &apierr.Error{Code: hosterr.Unavailable, Message: "the controller is stopping; read the logs again"}
	}
	return nil
}
