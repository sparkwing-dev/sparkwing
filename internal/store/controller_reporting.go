package store

import (
	"context"
	"database/sql"
	"slices"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// PrepareLogWrite checks the exact current writer and returns the run's sealed retention class.
func (t *Tenant) PrepareLogWrite(ctx context.Context, subject blob.LogSubject, actor runstate.Actor) (string, error) {
	class, _, err := t.PrepareLogCommit(ctx, subject, actor, nil)
	return class, err
}

// PrepareLogCommit checks the writer as PrepareLogWrite does and returns the object key of each requested slot by its
// index. A slot's key is the one stored when it opened; a slot nobody opened gets the key it would open with.
func (t *Tenant) PrepareLogCommit(ctx context.Context, subject blob.LogSubject, actor runstate.Actor, indexes []int64) (string, map[int64]string, error) {
	if subject.Team != string(t.team) {
		return "", nil, authorityError(hosterr.Forbidden, "log belongs to another team")
	}
	identity, err := logIdentity(subject)
	if err != nil {
		return "", nil, err
	}
	var class string
	var keys map[int64]string
	err = t.s.inTx(ctx, func(tx *storeTx) error {
		var err error
		if class, err = t.prepareLogWriteTx(ctx, tx, subject, actor); err != nil || len(indexes) == 0 {
			return err
		}
		if keys, err = logSlotKeysTx(ctx, tx, t.team, subject.RunID, identity.id, slices.Min(indexes)); err != nil {
			return err
		}
		for _, index := range indexes {
			if keys[index] != "" {
				continue
			}
			if keys[index], err = blob.LogObjectKey(subject, class, index); err != nil {
				return err
			}
		}
		return nil
	})
	return class, keys, err
}

func (t *Tenant) prepareLogWriteTx(ctx context.Context, tx *storeTx, subject blob.LogSubject, actor runstate.Actor) (string, error) {
	var class string
	if err := lockAuthorityThenRunTx(ctx, tx, t.team, subject.RunID, actor); err != nil {
		return "", err
	}
	if err := checkLogWriterTx(ctx, tx, t.team, subject, actor, false); err != nil {
		return "", err
	}
	var finished sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT log_retention_class,finished_at FROM runs WHERE team=? AND id=?`, t.team, subject.RunID).Scan(&class, &finished); err != nil {
		return "", err
	}
	// safety: only a finished run can be marked, so a live run's writes pay nothing for this check.
	if finished.Valid {
		if err := refuseRetiringRunTx(ctx, tx, t.team, subject.RunID); err != nil {
			return "", err
		}
	}
	if _, ok := blob.LogClassDays(class); !ok {
		return "", authorityError(hosterr.Unavailable, "invalid persisted log retention")
	}
	return class, nil
}

// LogSlot is what a signed log upload may store: its object key, byte size and upload deadline, all fixed when first
// signed, and whether its object is already committed, in which case the uploader has nothing left to send.
type LogSlot struct {
	RetentionClass string
	ObjectKey      string
	Size           int64
	UploadExpires  time.Time
	Committed      bool
}

// OpenLogSlot checks the writer as PrepareLogWrite does and, before the caller signs an upload URL, admits a new
// slot's bytes through the storage rule (see STORE-DATA.md, log slot accounting). Signing the slot again returns
// its first size and upload deadline, never others, and is refused once that deadline has passed unless the slot is
// committed, so no URL for a slot outlives its first signing by more than limits.LogUploadURLTTL.
func (t *Tenant) OpenLogSlot(ctx context.Context, subject blob.LogSubject, actor runstate.Actor, index, size int64) (LogSlot, error) {
	if subject.Team != string(t.team) {
		return LogSlot{}, authorityError(hosterr.Forbidden, "log belongs to another team")
	}
	if err := subject.Validate(); err != nil {
		return LogSlot{}, authorityError(apierr.BadRequest, "invalid log subject")
	}
	identity, err := logIdentity(subject)
	if err != nil {
		return LogSlot{}, err
	}
	if index < 0 || size < 1 {
		return LogSlot{}, authorityError(apierr.BadRequest, "invalid log upload slot")
	}
	var out LogSlot
	err = t.s.inTx(ctx, func(tx *storeTx) error {
		var err error
		if out.RetentionClass, err = t.prepareLogWriteTx(ctx, tx, subject, actor); err != nil {
			return err
		}
		slot, err := logSlotTx(ctx, tx, t.team, subject.RunID, identity.id, index)
		if err != nil {
			return err
		}
		now := tx.now(ctx)
		if slot.found {
			out.ObjectKey, out.Size, out.Committed = slot.key, slot.size, slot.committed
			out.UploadExpires = time.Unix(0, slot.created).Add(limits.LogUploadURLTTL)
			if !slot.committed && !now.Before(out.UploadExpires) {
				return authorityError(apierr.Conflict, "log upload slot expired before its object was committed")
			}
			return nil
		}
		key, err := blob.LogObjectKey(subject, out.RetentionClass, index)
		if err != nil {
			return err
		}
		out.ObjectKey, out.Size, out.UploadExpires = key, size, now.Add(limits.LogUploadURLTTL)
		return openLogSlotTx(ctx, tx, t.team, subject.RunID, identity, index, size, key, false)
	})
	return out, err
}

// WriteActivity records bounded masked detail under the current result writer's fence.
func (t *Tenant) WriteActivity(ctx context.Context, ref runspec.NodeRef, actor runstate.Actor, detail string) error {
	if err := boundedResultText(detail); err != nil {
		return err
	}
	return t.s.inTxOnce(ctx, func(tx *storeTx) error {
		if _, err := checkResultWriterTx(ctx, tx, t.team, ref, actor); err != nil {
			return err
		}
		if _, err := tx.execContext(ctx, `UPDATE nodes SET status_detail=? WHERE team=? AND run_id=? AND node_id=?`, detail, t.team, ref.RunID, ref.NodeID); err != nil {
			return err
		}
		return nil
	})
}

// LogUploadNow reads the authoritative clock used to assign log-slot deadlines.
// Filesystem signers use it to enforce the upload lifetime against the same clock.
func (s *Store) LogUploadNow(ctx context.Context) (time.Time, error) {
	return s.databaseNow(ctx)
}
