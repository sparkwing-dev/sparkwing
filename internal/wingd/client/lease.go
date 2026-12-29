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
	"strconv"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

const admissionCleanupTimeout = time.Second

// safety: this bounds how long an unanswering controller delays a finished job;
// finishCleanup keeps retrying the release after it.
const leaseReleaseTimeout = 5 * time.Second

type Lease struct {
	cl               *Client
	RunID            string
	Token            string
	Resources        wingwire.HostResources
	Semaphores       []string
	SoleRunUnderLoad bool
	ExternalCores    float64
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
			return nil, cl.admissionError(state.Evicted)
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
		revision := state.Revision
		state = wingd.AdmissionHTTPState{}
		if err := cl.admissionCall(ctx, http.MethodGet, "/requests/"+url.PathEscape(id)+"?wait=true&after="+strconv.FormatUint(revision, 10), nil, &state, 0); err != nil {
			return nil, err
		}
	}
}

func (cl *Client) newLease(ctx context.Context, state wingd.AdmissionHTTPState) *Lease {
	grant := state.Grant
	ctx, cancel := context.WithCancel(cl.clientContext(ctx))
	return &Lease{
		cl: cl, id: state.ID, revision: state.Revision, ctx: ctx, cancel: cancel, RunID: grant.RunID, Token: grant.LeaseToken,
		Resources: grant.Resources, Semaphores: grant.Semaphores, SoleRunUnderLoad: grant.SoleRunUnderLoad, ExternalCores: grant.ExternalCores,
		releaseTimeout: leaseReleaseTimeout,
	}
}

// Reattach observes a durable lease after a controller restart.
func (cl *Client) Reattach(ctx context.Context, token, runID string) (*Lease, error) {
	var state wingd.AdmissionHTTPState
	if err := cl.admissionCall(ctx, http.MethodGet, "/leases/"+url.PathEscape(token), nil, &state, 0); err != nil {
		if admissionNotFound(err) {
			return nil, errors.Join(ErrReattachRejected, err)
		}
		return nil, err
	}
	if state.Grant == nil || (runID != "" && state.Grant.RunID != runID) {
		return nil, ErrReattachRejected
	}
	return cl.newLease(ctx, state), nil
}

func (cl *Client) cleanupAdmission(ctx context.Context, path string) error {
	return cl.cleanupAdmissionWithin(ctx, path, admissionCleanupTimeout)
}

func (cl *Client) cleanupAdmissionWithin(ctx context.Context, path string, timeout time.Duration) error {
	ctx = context.WithoutCancel(ctx)
	err := cl.deleteAdmission(ctx, path, timeout)
	if errors.Is(err, context.DeadlineExceeded) {
		cl.opts.logf("machine admission release was not acknowledged within %s; retrying until the controller answers", timeout)
		go cl.finishCleanup(ctx, path)
	}
	return err
}

// safety: a runner outlives its jobs, so holder liveness cannot return this capacity while the runner lives.
// The path names one ticket or request key, never a participant, so a late retry cannot free a newer lease.
// Nothing joins this goroutine: once the process exits, holder liveness returns the capacity instead.
func (cl *Client) finishCleanup(ctx context.Context, path string) {
	err := context.DeadlineExceeded
	for errors.Is(err, context.DeadlineExceeded) {
		err = cl.deleteAdmission(ctx, path, leaseReleaseTimeout)
	}
	if err != nil {
		cl.opts.logf("machine admission release was refused; its capacity stays held until this process exits: %v", err)
		return
	}
	cl.opts.logf("machine admission release was acknowledged after retrying")
}

func (cl *Client) deleteAdmission(ctx context.Context, path string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := cl.admissionCall(ctx, http.MethodDelete, path, nil, nil, 0)
	if admissionNotFound(err) {
		return nil
	}
	return err
}

// Release returns the lease's capacity. When the controller does not answer in time it returns
// context.DeadlineExceeded and keeps retrying until the controller answers or the process exits.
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

// Watch observes durable lease cancellation until Release.
func (l *Lease) Watch(onEvicted func(wingwire.Evicted)) {
	if err := l.WatchControl(onEvicted, nil); err != nil {
		l.cl.opts.logf("lease %s: watch ended: %v", l.RunID, err)
	}
}

// WatchControl joins request-based lease watching and reports lost authority.
func (l *Lease) WatchControl(onEvicted func(wingwire.Evicted), onCancel func(wingwire.Cancel)) error {
	revision := l.revision
	for l.ctx.Err() == nil {
		var state wingd.AdmissionHTTPState
		err := l.cl.admissionCall(l.ctx, http.MethodGet, "/requests/"+url.PathEscape(l.id)+"/watch?wait=true&after="+strconv.FormatUint(revision, 10), nil, &state, 0)
		if l.ctx.Err() != nil {
			break
		}
		if err != nil {
			if admissionNotFound(err) {
				return errors.Join(ErrReattachRejected, err)
			}
			return err
		}
		revision = state.Revision
		if state.Evicted != nil {
			if onEvicted != nil {
				onEvicted(*state.Evicted)
			}
			return nil
		}
		if state.Cancel != nil {
			if onCancel != nil {
				onCancel(*state.Cancel)
			}
			return nil
		}
		if state.State == "released" {
			return ErrReattachRejected
		}
	}
	return nil //nolint:nilerr // safety: Release cancels observation after relinquishing authority.
}

func (cl *Client) CancelLease(ctx context.Context, runID string) (bool, error) {
	var result wingwire.CancelLeaseAck
	err := cl.admissionCall(ctx, http.MethodPost, "/cancel", wingwire.CancelLease{RunID: runID}, &result, readOnlyRetryLimit)
	return result.Found, err
}
