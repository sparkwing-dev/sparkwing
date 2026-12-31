package store

import (
	"errors"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func revokeCredential(t testing.TB, s *Store, prefix string) {
	t.Helper()
	if err := s.inTx(t.Context(), func(tx *storeTx) error {
		return tx.operator.revokeAuthorityTx(t.Context(), tx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix})
	}); err != nil {
		t.Fatal(err)
	}
}

func revokeCredentialTx(t testing.TB, tx *storeTx, prefix string) {
	t.Helper()
	if err := tx.operator.revokeAuthorityTx(t.Context(), tx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}); err != nil {
		t.Fatal(err)
	}
}

func refusalIs(err error, code apierr.Code, message string) bool {
	var refusal *apierr.Error
	return errors.As(err, &refusal) && refusal.Code == code && refusal.Message == message
}

func authorityEnded(err error) bool {
	return refusalIs(err, hosterr.Unauthenticated, "authority has ended")
}
