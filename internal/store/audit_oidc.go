package store

import (
	"context"
	"encoding/hex"
	"errors"
)

// OIDCAuditDigester computes keyed audience and subject digests using external
// deployment keys. An empty keyID chooses the current key; a named key must be retained.
type OIDCAuditDigester interface {
	OIDCAuditDigest(keyID, field, value string) (string, string, error)
}

func (s *Store) oidcAuditDigest(keyID, field, value string) (string, auditDigest, error) {
	if s.auditDigests == nil {
		return "", auditDigest{}, errors.New("OIDC audit digest key is unavailable")
	}
	id, encoded, err := s.auditDigests.OIDCAuditDigest(keyID, field, value)
	if err != nil {
		return "", auditDigest{}, err
	}
	raw, err := hex.DecodeString(encoded)
	if err != nil || len(raw) != 32 || len(id) != 64 {
		return "", auditDigest{}, errors.New("invalid OIDC audit digest")
	}
	var digest auditDigest
	copy(digest.sum[:], raw)
	return id, digest, nil
}

func installAuditUpdateGuard(ctx context.Context, tx *storeTx) error {
	if tx.dialect == DialectPostgres {
		_, err := tx.execContext(ctx, `CREATE FUNCTION reject_audit_mutation() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF TG_OP = 'DELETE' THEN
  IF OLD.recorded_at < `+auditRetentionCutoffSQL(tx.dialect)+` THEN RETURN OLD; END IF;
 END IF;
 RAISE EXCEPTION 'audit events are append-only within retention'; END $$`)
		return err
	}
	_, err := tx.execContext(ctx, `CREATE TRIGGER audit_events_no_UPDATE BEFORE UPDATE ON audit_events BEGIN SELECT RAISE(ABORT, 'audit events are append-only'); END`)
	return err
}
