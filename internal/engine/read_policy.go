package engine

import (
	"context"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/releaseauth"
)

func newPolicyReader() (*Resolver, error) {
	dir, err := defaultCacheDirectory()
	if err != nil {
		return nil, err
	}
	keys, err := releaseauth.PublicKeys()
	if err != nil {
		return nil, err
	}
	return &Resolver{config: Config{CacheDirectory: dir, HTTPClient: releaseasset.NewClient(), TrustedKeys: keys}}, nil
}

func ReadIndex(ctx context.Context, now time.Time) (VerifiedIndex, error) {
	reader, err := newPolicyReader()
	if err != nil {
		return VerifiedIndex{}, err
	}
	result, err := reader.indexPolicy(ctx, now, false)
	return result.Index, err
}

func CachedEngineVersion(ctx context.Context, pin engineid.Pin) (string, error) {
	reader, err := newPolicyReader()
	if err != nil {
		return "", err
	}
	version, err := SDKVersionForPin(pin)
	if err != nil {
		return "", err
	}
	if pin.Replacement != "" {
		return installedEngineVersion()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := time.Now()
	policy := reader.localIndex(now)
	sdk, _, err := SelectSDK(policy.Index, pin.SDK, version, now)
	if err != nil {
		return "", err
	}
	return SelectEngine(policy.Index, sdk, now)
}
