package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

const admissionCleanupTimeout = time.Second

// safety: a long-lived runner can hold leases, so holder liveness does not recover
// a release lost to a brief controller stall.
const leaseReleaseTimeout = 5 * time.Second

type Lease struct {
	cl               *Client
	RunID            string
	Token            string
	Resources        wingwire.HostResources
	SoleRunUnderLoad bool
	id               string
	revision         uint64
	ctx              context.Context
	cancel           context.CancelFunc
	once             sync.Once
	releaseErr       error
	releaseTimeout   time.Duration
}

func (cl *Client) Acquire(ctx context.Context, req wingwire.AdmissionRequest, onQueued func(wingwire.Queued)) (held *Lease, resultErr error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(cl.clientContext(ctx), cancel)
	defer stop()
	pid := req.PID
	if pid == 0 {
		pid = os.Getpid()
	}
	birth, err := procgroup.ProcessBirth(pid)
	if err != nil {
		return nil, fmt.Errorf("wingd/client: holder process: %w", err)
	}
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	request := wingd.AdmissionHTTPRequest{RequestKey: hex.EncodeToString(key[:]), Request: req, RootPID: pid, ProcessBirth: birth}
	granted := false
	defer func() {
		if granted || ctx.Err() == nil {
			return
		}
		resultErr = errors.Join(resultErr, cl.cleanupAdmission(ctx, "/requests/by-key/"+request.RequestKey))
	}()
	var state wingd.AdmissionHTTPState
	if err := cl.admissionCall(ctx, http.MethodPost, "/requests", request, &state, 0); err != nil {
		return nil, err
	}
	id := state.ID
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if state.Grant != nil {
			granted = true
			return cl.newLease(ctx, state), nil
		}
		if state.Evicted != nil {
			return nil, &AdmissionError{Policy: state.Evicted.Policy, Key: state.Evicted.Key, Reason: state.Evicted.Reason}
		}
		if state.Cancel != nil {
			return nil, &cancelledError{Reason: state.Cancel.Reason}
		}
		if state.State == "released" {
			return nil, ErrReattachRejected
		}
		if id == "" {
			return nil, errors.New("wingd/client: admission returned no request ticket")
		}
		if state.Queued != nil && onQueued != nil {
			onQueued(*state.Queued)
		}
		state = wingd.AdmissionHTTPState{}
		if err := cl.admissionCall(ctx, http.MethodGet, "/requests/"+url.PathEscape(id)+"?wait=true", nil, &state, 0); err != nil {
			return nil, err
		}
	}
}

func (cl *Client) newLease(ctx context.Context, state wingd.AdmissionHTTPState) *Lease {
	grant := state.Grant
	ctx, cancel := context.WithCancel(cl.clientContext(ctx))
	return &Lease{
		cl: cl, id: state.ID, revision: state.Revision, ctx: ctx, cancel: cancel, RunID: grant.RunID, Token: grant.LeaseToken,
		Resources: grant.Resources, SoleRunUnderLoad: grant.SoleRunUnderLoad,
		releaseTimeout: leaseReleaseTimeout,
	}
}

func (cl *Client) cleanupAdmission(ctx context.Context, path string) error {
	return cl.cleanupAdmissionWithin(ctx, path, admissionCleanupTimeout)
}

func (cl *Client) cleanupAdmissionWithin(ctx context.Context, path string, timeout time.Duration) error {
	// safety: PID liveness recovers capacity if shutdown prevents an explicit release.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	err := cl.admissionCall(ctx, http.MethodDelete, path, nil, nil, 0)
	if admissionNotFound(err) {
		return nil
	}
	return err
}

func (l *Lease) Release() error {
	l.once.Do(func() {
		l.cancel()
		l.releaseErr = l.cl.cleanupAdmissionWithin(l.ctx, "/requests/"+url.PathEscape(l.id), l.releaseTimeout)
		l.releaseErr = errors.Join(l.releaseErr, l.cl.Close())
	})
	return l.releaseErr
}

// QueueState reads the machine queue from this lease's controller.
func (l *Lease) QueueState(ctx context.Context) (wingwire.QueueState, error) {
	return l.cl.QueueState(ctx)
}

// HeldAt confirms the queue snapshot fell within this exact ticket's grant.
func (l *Lease) HeldAt(ctx context.Context, revision uint64) bool {
	if revision < l.revision || l.ctx.Err() != nil {
		return false
	}
	var state wingd.AdmissionHTTPState
	err := l.cl.admissionCall(ctx, http.MethodGet, "/requests/"+url.PathEscape(l.id), nil, &state, readOnlyRetryLimit)
	return err == nil && state.State == "granted" && state.Grant != nil && state.Grant.LeaseToken == l.Token && l.ctx.Err() == nil
}

// WatchControl joins request-based lease watching and reports lost authority.
func (l *Lease) WatchControl(onCancel func(wingwire.Cancel)) error {
	for l.ctx.Err() == nil {
		var state wingd.AdmissionHTTPState
		err := l.cl.admissionCall(l.ctx, http.MethodGet, "/requests/"+url.PathEscape(l.id)+"/watch?wait=true", nil, &state, 0)
		if l.ctx.Err() != nil {
			break
		}
		if err != nil {
			if admissionNotFound(err) {
				return errors.Join(ErrReattachRejected, err)
			}
			return err
		}
		if state.Cancel != nil {
			if onCancel != nil {
				onCancel(*state.Cancel)
			}
			return nil
		}
		if state.Grant == nil {
			return ErrReattachRejected
		}
	}
	return nil //nolint:nilerr // safety: Release cancels observation after relinquishing authority.
}
