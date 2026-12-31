package main

import (
	"crypto/ed25519"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/releaseauth"
)

func releasePublicKeys() ([]ed25519.PublicKey, error) {
	if len(updateVerifyKey) != 0 {
		if isPlaceholderUpdateKey(updateVerifyKey) {
			return nil, errors.New("release verification key is not armed")
		}
		return []ed25519.PublicKey{updateVerifyKey}, nil
	}
	return releaseauth.PublicKeys()
}

func isPlaceholderUpdateKey(key ed25519.PublicKey) bool {
	if len(key) != ed25519.PublicKeySize {
		return true
	}
	for _, b := range key {
		if b != 0 {
			return false
		}
	}
	return true
}

type verifiedReleaseAsset struct {
	bytes  []byte
	digest string
}

func fromSharedVerified(asset releaseasset.Verified) verifiedReleaseAsset {
	return verifiedReleaseAsset{bytes: asset.Bytes(), digest: asset.Digest()}
}
