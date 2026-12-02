package store

import (
	"context"
	"database/sql"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// LaunchAccountLimit is the number of accounts admitted without operator approval.
const LaunchAccountLimit = 100

type billingPolicyRow struct {
	tier string
	// safety: backingCents is the prepaid balance that backs this tier, at most one tier above the history tier.
	backingCents int64
	vCPU         int64
	duration     time.Duration
	paidCents    int64
	cleanAge     time.Duration
	prepay       bool
	// safety: refillCents, refillsPerDay and refillWeekCents cap refills as a stolen-card brake; zero leaves the
	// team's own limits.
	refillCents, refillsPerDay, refillWeekCents int64
}

// safety: the standing refill caps; a team that outgrows them asks for the next tier.
var billingPolicy = [...]billingPolicyRow{
	{"New", 0, 8, 4 * time.Hour, 0, 0, true, 5000, 1, 10000},
	{"Established", 2000, 32, 4 * time.Hour, 0, 0, true, 20000, 2, 50000},
	{"Trusted", 10000, 128, 6 * time.Hour, 5000, 30 * 24 * time.Hour, true, 100000, 3, 300000},
	{"High", 50000, 512, 6 * time.Hour, 50000, 30 * 24 * time.Hour, false, 0, 0, 0},
}

// StandingHistory is the payment record a team's history tier is earned from.
type StandingHistory struct {
	Tier           string
	PaidMicro      int64
	FirstPaidAt    time.Time
	LastIncidentAt time.Time
}

type standingPolicy struct {
	row           billingPolicyRow
	history       StandingHistory
	prepayCeiling string
}

func (h StandingHistory) earns(row billingPolicyRow, now time.Time) bool {
	earned := h.PaidMicro > 0
	if row.paidCents > 0 {
		earned = h.PaidMicro >= row.paidCents*MicroCreditsPerCent
	}
	if row.cleanAge > 0 {
		earned = earned && !h.FirstPaidAt.IsZero() && !now.Before(h.FirstPaidAt.Add(row.cleanAge)) && (h.LastIncidentAt.IsZero() || !now.Before(h.LastIncidentAt.Add(row.cleanAge)))
	}
	return earned
}

func prepayCeiling(earned int) int {
	if earned+1 < len(billingPolicy) && billingPolicy[earned+1].prepay {
		return earned + 1
	}
	return earned
}

func standingPolicyTx(ctx context.Context, q rowQuerier, team Team, now time.Time, trust string, held bool, mode capability.PaymentMode) (standingPolicy, error) {
	var paid, first, incident sql.NullInt64
	var p standingPolicy
	err := q.QueryRowContext(ctx, `SELECT
 (SELECT SUM(amount_micro) FROM credit_grants WHERE team=? AND payment_mode=? AND (kind=? OR (kind=? AND reverses_kind='paid'))),
 (SELECT MIN(g.created_at) FROM credit_grants g WHERE g.team=? AND g.payment_mode=? AND g.kind=? AND
 g.amount_micro+COALESCE((SELECT SUM(r.amount_micro) FROM credit_grants r WHERE r.team=g.team AND r.payment_mode=g.payment_mode AND r.kind='reversal' AND r.reverses_kind='paid' AND r.reverses=g.reference AND g.reference<>''),0)>0),
 (SELECT MAX(COALESCE(released_at,created_at)) FROM credit_freezes WHERE team=? AND payment_mode=? AND no_fault=0)`, team, mode, CreditGrantPaid, creditGrantReversal, team, mode, CreditGrantPaid, team, mode).Scan(&paid, &first, &incident)
	if err != nil {
		return p, err
	}
	p.history.PaidMicro = paid.Int64
	if first.Valid {
		p.history.FirstPaidAt = time.Unix(0, first.Int64)
	}
	if incident.Valid {
		p.history.LastIncidentAt = time.Unix(0, incident.Int64)
	}
	balance, err := creditBalanceInModeTx(ctx, q, team, mode)
	if err != nil {
		return p, err
	}
	earned, backed := 0, 0
	for i, row := range billingPolicy[1:] {
		if p.history.earns(row, now) {
			earned = i + 1
		} else if row.cleanAge > 0 && p.history.PaidMicro >= row.paidCents*MicroCreditsPerCent && !p.history.FirstPaidAt.IsZero() && !held && trust != billingTrustGranted {
			deadline := p.history.FirstPaidAt.Add(row.cleanAge)
			if incident := p.history.LastIncidentAt.Add(row.cleanAge); incident.After(deadline) {
				deadline = incident
			}
			noteClaimWake(ctx, deadline)
		}
		if balance >= row.backingCents*MicroCreditsPerCent {
			backed = i + 1
		}
	}
	ceiling := prepayCeiling(earned)
	p.history.Tier, p.prepayCeiling = billingPolicy[earned].tier, billingPolicy[ceiling].tier
	p.row = billingPolicy[max(earned, min(backed, ceiling))]
	switch {
	case held:
		p.row = billingPolicyRow{tier: "Held"}
	case trust == billingTrustGranted:
		p.row = billingPolicy[len(billingPolicy)-1]
	}
	return p, nil
}

const activeCloudCPUSQL = `SELECT COALESCE(SUM(c.cpu_class),0) FROM billing_awards a JOIN credit_charges c ON c.team=a.team AND c.capability_prefix=a.capability_prefix AND c.kind='reservation' WHERE c.payment_mode=? AND a.team=? AND a.executor_class='cloud' AND a.settled_at IS NULL`

// safety: the claim rechecks under the team's ledger lock before it reserves capacity.
func checkCloudCapacityTx(ctx context.Context, view ledgerView, cores int64) error {
	tx, team := view.tx, view.team
	standing, err := trustStandingTx(ctx, tx, team, tx.now(ctx))
	if err != nil {
		return err
	}
	if standing.Tier == "Held" {
		return &InsufficientCreditsError{Hold: standing.HoldCause}
	}
	if cores > standing.CloudVCPU {
		return authorityError(apierr.BadRequest, "job exceeds "+standing.Tier+" standing Cloud vCPU limit")
	}
	mode, err := creditPaymentMode(ctx, tx)
	if err != nil {
		return err
	}
	var active int64
	err = tx.QueryRowContext(ctx, activeCloudCPUSQL, mode, team).Scan(&active)
	if err != nil {
		return err
	}
	if active+cores > standing.CloudVCPU {
		return authorityError(hosterr.LockHeld, "Cloud work waits for "+standing.Tier+" standing vCPU capacity")
	}
	return nil
}
