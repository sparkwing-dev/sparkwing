package store

import "context"

// ExerciseLedgerSavepointForTest checks retained and rolled-back team acquisitions in one transaction.
func (s *Store) ExerciseLedgerSavepointForTest(ctx context.Context, a, b Team, check func(Team, bool)) error {
	return s.inTx(ctx, func(tx *storeTx) error {
		if err := lockFinancialTeamsTx(ctx, tx, a, b); err != nil {
			return err
		}
		if _, err := lockLedgerTx(ctx, tx, a); err != nil {
			return err
		}
		point, err := savepointTx(ctx, tx, "ledger_probe")
		if err != nil {
			return err
		}
		if _, err := lockLedgerTx(ctx, tx, b); err != nil {
			return err
		}
		check(a, true)
		check(b, true)
		if err := point.rollback(ctx, tx); err != nil {
			return err
		}
		check(a, true)
		check(b, false)
		if _, err := lockLedgerTx(ctx, tx, a); err != nil {
			return err
		}
		if _, err := lockLedgerTx(ctx, tx, b); err != nil {
			return err
		}
		check(a, true)
		check(b, true)
		if err := point.release(ctx, tx); err != nil {
			return err
		}
		check(a, true)
		check(b, true)
		return nil
	})
}
