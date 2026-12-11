package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func runBilling(ctx context.Context, inv clisurface.Invocation) error {
	return runBillingCommand(ctx, inv, os.Stdout, func(ctx context.Context, profile string) (controllerwire.BillingManager, func(), error) {
		options, closeTransport, err := connectorFor(inv.Command.Path)(ctx, profile)
		if err != nil {
			return nil, nil, err
		}
		manager, err := client.NewBillingManager(options)
		if err != nil {
			closeTransport()
			return nil, nil, err
		}
		return manager, closeTransport, nil
	})
}

func runBillingCommand(ctx context.Context, inv clisurface.Invocation, out io.Writer, connect func(context.Context, string) (controllerwire.BillingManager, func(), error)) error {
	if inv.Help() || inv.Command.Path == "sparkwing billing" {
		return writeCommandHelp(surfaceHelp(inv.Command), out, inv.Output(color.IsInteractiveStdout()))
	}
	manager, closeTransport, err := connect(ctx, inv.Value("profile"))
	if err != nil {
		return err
	}
	defer closeTransport()
	return manageBilling(ctx, inv, manager, out)
}

func manageBilling(ctx context.Context, inv clisurface.Invocation, manager controllerwire.BillingManager, out io.Writer) error {
	format := inv.Output(color.IsInteractiveStdout())
	switch inv.Command.Path {
	case "sparkwing billing balance":
		balance, err := manager.ReadBalance(ctx)
		if err != nil {
			return err
		}
		return writeBalance(out, format, balance)
	case "sparkwing billing standing":
		standing, err := manager.ReadStanding(ctx)
		if err != nil {
			return err
		}
		return writeStanding(out, format, standing)
	case "sparkwing billing request-tier":
		made, err := manager.RequestStanding(ctx, controllerwire.StandingRequestWrite{Tier: inv.Value("tier"), Message: inv.Value("message")})
		if err != nil {
			return err
		}
		switch format {
		case "json":
			return json.NewEncoder(out).Encode(made)
		case "plain":
			_, err = fmt.Fprintln(out, made.ID)
			return err
		}
		_, err = fmt.Fprintf(out, "Sent your request for %s standing, higher limits or larger payments (%s). An operator will review your message; check with %s.\n", opsview.DisplayText(made.Tier), opsview.DisplayText(made.ID), followUpCommand("billing standing"))
		return err
	case "sparkwing billing refill":
		return manageRefill(ctx, inv, manager, out, format)
	}
	return &clisurface.UsageError{Path: inv.Command.Path, Message: "unknown billing command"}
}

type balanceReport struct {
	Team         string `json:"team"`
	Credits      int64  `json:"credits"`
	PrepaidCents int64  `json:"prepaid_cents"`
	BalanceMicro int64  `json:"balance_micro"`
	Frozen       bool   `json:"frozen"`
	HoldCause    string `json:"hold_cause,omitempty"`
}

var holdNotices = map[string]string{
	"dispute":             "Cloud work is stopped while a payment dispute is open. Contact support to resolve it. Your own runners keep working.",
	"early_fraud_warning": "Cloud work is stopped because the card issuer reported possible fraud. Contact support. Your own runners keep working.",
	"revoked":             "Sparkwing support revoked this team's Cloud standing, so Cloud work is stopped. Contact support.",
}

func writeBalance(out io.Writer, format string, b controllerwire.TeamBalance) error {
	// safety: credits and cents truncate toward zero, as on the billing page. The cents are scaled in big.Int because
	// balance_micro*100 overflows int64 for a large balance.
	cents := new(big.Int).Mul(big.NewInt(b.BalanceMicro), big.NewInt(100))
	cents.Quo(cents, new(big.Int).Mul(big.NewInt(b.MicroPerCredit), big.NewInt(b.CreditsPerDollar)))
	if !cents.IsInt64() {
		return &apierr.Error{Code: apierr.ProtocolError, Message: "controller returned a balance too large to show in cents"}
	}
	r := balanceReport{
		Team:         b.Team,
		Credits:      b.BalanceMicro / b.MicroPerCredit,
		PrepaidCents: cents.Int64(),
		BalanceMicro: b.BalanceMicro,
		Frozen:       b.Frozen,
		HoldCause:    b.HoldCause,
	}
	switch format {
	case "json":
		return json.NewEncoder(out).Encode(r)
	case "plain":
		_, err := fmt.Fprintln(out, r.Credits)
		return err
	}
	unit := "credits"
	if r.Credits == 1 {
		unit = "credit"
	}
	var s strings.Builder
	fmt.Fprintf(&s, "Team: %s\nBalance: %s %s, %s prepaid\n", opsview.DisplayText(r.Team), groupDigits(r.Credits), unit, fmtSignedDollars(r.PrepaidCents))
	switch {
	case r.Frozen || r.HoldCause != "":
		notice, ok := holdNotices[r.HoldCause]
		if !ok {
			notice = "Sparkwing support placed a hold on this team, so Cloud work is stopped. Contact support."
		}
		s.WriteString(notice + "\n")
	case r.BalanceMicro <= 0:
		s.WriteString("The balance is empty, so Cloud work cannot run. Add funds on the billing page or turn on automatic refill; your own runners keep working.\n")
	}
	_, err := io.WriteString(out, s.String())
	return err
}

func groupDigits(n int64) string {
	digits := strconv.FormatInt(n, 10)
	sign := ""
	if n < 0 {
		sign, digits = "-", digits[1:]
	}
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return sign + digits
}

func fmtSignedDollars(cents int64) string {
	// hack: fmtDollars prints whole dollars bare and cannot sign, but a usage charge can leave a balance negative.
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s$%s.%02d", sign, groupDigits(cents/100), cents%100)
}

func writeStanding(out io.Writer, format string, s controllerwire.TeamStanding) error {
	switch format {
	case "json":
		return json.NewEncoder(out).Encode(s)
	case "plain":
		_, err := fmt.Fprintln(out, s.Tier)
		return err
	}
	if _, err := fmt.Fprintf(out, "Standing: %s\nHistory tier: %s\nPrepaid funds can reach: %s\n", opsview.DisplayText(s.Tier), opsview.DisplayText(s.History.Tier), opsview.DisplayText(s.PrepayCeiling)); err != nil {
		return err
	}
	if r := s.Request; r != nil {
		line := fmt.Sprintf("Request: %s %s, sent %s", opsview.DisplayText(r.Tier), opsview.DisplayText(r.State), time.Unix(r.RequestedAt, 0).UTC().Format(time.RFC3339))
		if r.DecisionReason != "" {
			line += " (" + opsview.DisplayText(r.DecisionReason) + ")"
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}

var refillChangeFlags = []string{"enable", "disable", "threshold", "amount", "week-limit", "month-limit"}

// safety: only the flags given change the current settings, so changing the amount never turns refill on or clears
// a limit by accident.
func manageRefill(ctx context.Context, inv clisurface.Invocation, manager controllerwire.BillingManager, out io.Writer, format string) error {
	refill, err := manager.ReadRefill(ctx)
	if err != nil {
		return err
	}
	changed := false
	for _, name := range refillChangeFlags {
		changed = changed || inv.Has(name)
	}
	if changed {
		w := controllerwire.RefillWrite{
			Enabled: refill.Enabled, ThresholdCents: refill.ThresholdCents, AmountCents: refill.AmountCents,
			WeekLimitCents: refill.WeekLimitCents, MonthLimitCents: refill.MonthLimitCents,
		}
		if inv.Has("enable") {
			w.Enabled = true
		}
		if inv.Has("disable") {
			w.Enabled = false
		}
		for name, field := range map[string]*int64{"threshold": &w.ThresholdCents, "amount": &w.AmountCents, "week-limit": &w.WeekLimitCents, "month-limit": &w.MonthLimitCents} {
			if !inv.Has(name) {
				continue
			}
			cents, ok := parseDollarCents(inv.Value(name))
			if !ok {
				return &clisurface.UsageError{Path: inv.Command.Path, Message: fmt.Sprintf("--%s takes a dollar amount such as 25 or 12.50", name)}
			}
			*field = cents
		}
		if err := manager.SetRefill(ctx, w); err != nil {
			return err
		}
		if refill, err = manager.ReadRefill(ctx); err != nil {
			return err
		}
	}
	return writeRefill(out, format, refill)
}

var dollarPattern = regexp.MustCompile(`^\$?(\d{1,9})(?:\.(\d{1,2}))?$`)

func parseDollarCents(s string) (int64, bool) {
	m := dollarPattern.FindStringSubmatch(strings.ReplaceAll(strings.TrimSpace(s), ",", ""))
	if m == nil {
		return 0, false
	}
	dollars, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, false
	}
	cents, err := strconv.ParseInt(m[2]+strings.Repeat("0", 2-len(m[2])), 10, 64)
	return dollars*100 + cents, err == nil
}

func fmtDollars(cents int64) string {
	if cents%100 == 0 {
		return fmt.Sprintf("$%d", cents/100)
	}
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}

var refillLimitNames = map[string]string{
	"standing_size":   "the standing's per-refill cap",
	"standing_daily":  "the standing's refills per day",
	"standing_weekly": "the standing's weekly cap",
	"team_weekly":     "the team's weekly limit",
	"team_monthly":    "the team's monthly limit",
}

func writeRefill(out io.Writer, format string, r controllerwire.TeamRefill) error {
	state := map[bool]string{true: "on", false: "off"}[r.Enabled]
	switch format {
	case "json":
		return json.NewEncoder(out).Encode(r)
	case "plain":
		_, err := fmt.Fprintln(out, state)
		return err
	}
	limit := func(cents int64) string {
		if cents == 0 {
			return "none"
		}
		return fmtDollars(cents)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Automatic refill: %s\n", state)
	fmt.Fprintf(&b, "Threshold: %s\nAmount: %s (%s to %s)\n", fmtDollars(r.ThresholdCents), fmtDollars(r.AmountCents), fmtDollars(r.MinAmountCents), fmtDollars(r.MaxAmountCents))
	fmt.Fprintf(&b, "Team limits: %s a week, %s a month\n", limit(r.WeekLimitCents), limit(r.MonthLimitCents))
	if r.Caps == (controllerwire.RefillCaps{}) {
		b.WriteString("Standing refill caps: none; maximum per payment and team limits apply\n")
	} else {
		fmt.Fprintf(&b, "Refill caps: %s per refill, %d a day, %s a week\n", fmtDollars(r.Caps.AmountCents), r.Caps.PerDay, fmtDollars(r.Caps.WeekCents))
	}
	fmt.Fprintf(&b, "Refilled: %s in the last 7 days, %s in the last 30 days\n", fmtDollars(r.WeekCents), fmtDollars(r.MonthCents))
	if r.Open {
		b.WriteString("A refill is in progress.\n")
	}
	if r.FailedAt > 0 {
		fmt.Fprintf(&b, "The last refill failed at %s", time.Unix(r.FailedAt, 0).UTC().Format(time.RFC3339))
		if r.Failure != "" {
			fmt.Fprintf(&b, " (%s)", opsview.DisplayText(r.Failure))
		}
		b.WriteString(". Update your card on the billing page, then add funds to start refills again.\n")
	}
	if r.Enabled && r.Limit != "" {
		name := refillLimitNames[r.Limit]
		if r.Limit == "payment_size" {
			name = "the maximum per payment; contact us through " + followUpCommand("billing request-tier") + " for larger payments"
		} else if name == "" {
			name = opsview.DisplayText(r.Limit)
		}
		fmt.Fprintf(&b, "The next refill is stopped by %s; Cloud work stops when the credits run out.\n", name)
	}
	_, err := io.WriteString(out, b.String())
	return err
}
