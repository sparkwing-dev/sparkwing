package blob

import (
	"context"
	"errors"
	"io"
	"math"
)

func verifyStoredBlob(ctx context.Context, bytes Store, authority Authority, digest Digest) (int64, error) {
	return copyVerifiedBlob(ctx, func(ctx context.Context, digest Digest) (VerifiedReader, error) {
		return bytes.Get(ctx, GetRequest{Authority: authority, Digest: digest})
	}, digest, io.Discard, -1)
}

func copyVerifiedBlob(ctx context.Context, get func(context.Context, Digest) (VerifiedReader, error), digest Digest, dst io.Writer, limit int64) (size int64, err error) {
	if err := context.Cause(ctx); err != nil {
		return 0, err
	}
	r, err := get(ctx, digest)
	if r != nil {
		defer func() { err = errors.Join(err, r.Close(), context.Cause(ctx)) }()
	}
	if err != nil {
		return 0, err
	}
	if r == nil {
		return 0, ErrIntegrity
	}
	var src io.Reader = &contextReader{ctx: ctx, reader: r}
	if limit >= 0 && limit < math.MaxInt64 {
		src = io.LimitReader(src, limit+1)
	}
	size, err = io.Copy(dst, src)
	if err == nil && (!r.Verified() || limit >= 0 && size > limit) {
		err = ErrIntegrity
	}
	return size, err
}

// IsCacheMiss accepts only absence, corrupt data and exhausted cache budgets.
// Joined refusals must remain errors even when another cause permits a miss.
func IsCacheMiss(err error) bool {
	// safety: errors.Is stops at the first matching branch of a join, so each cause is walked.
	switch cause := any(err).(type) {
	case interface{ Unwrap() []error }:
		causes := cause.Unwrap()
		if len(causes) == 0 {
			return false
		}
		for _, nested := range causes {
			if !IsCacheMiss(nested) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return IsCacheMiss(cause.Unwrap())
	default:
		return err != nil && (errors.Is(err, ErrNotFound) || errors.Is(err, ErrIntegrity) || errors.Is(err, ErrBudget))
	}
}
