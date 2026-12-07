package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

type auditSystem string

const (
	auditController      auditSystem = "controller"
	auditPaymentProvider auditSystem = "payment_provider"
	auditBreakGlass      auditSystem = "sparkwing-controller admin"
)

type auditActor struct {
	subject   capability.Subject
	authority capability.AuthorityRef
	holder    string
	system    auditSystem
}

func auditPrincipalActor(p capability.Principal) auditActor {
	return auditActor{subject: p.Capability.Subject, authority: p.Authority, holder: p.Capability.Binding.Holder}
}

func auditAccountActor(id string) auditActor {
	return auditActor{subject: capability.Subject{Kind: capability.SubjectAccount, ID: id}}
}

func (a auditActor) projection() (string, bool, error) {
	if a.system != "" {
		if !auditOneOf(a.system, string(auditController), string(auditPaymentProvider), string(auditBreakGlass)) || a.subject != (capability.Subject{}) || a.authority != (capability.AuthorityRef{}) || a.holder != "" {
			return "", false, fmt.Errorf("%w: invalid audit actor", ErrInvalidInput)
		}
		return string(a.system), false, nil
	}
	if a.subject.ID == "" {
		return "", false, fmt.Errorf("%w: missing audit actor", ErrInvalidInput)
	}
	if a.subject.Kind == capability.SubjectAccount {
		if strings.ContainsAny(a.subject.ID, "@\r\n\t ") {
			return "", false, fmt.Errorf("%w: invalid account actor", ErrInvalidInput)
		}
		return a.subject.ID, true, nil
	}
	if !auditOneOf(a.subject.Kind, string(capability.SubjectMachine), string(capability.SubjectService), string(capability.SubjectOperator), string(capability.SubjectLocal)) {
		return "", false, fmt.Errorf("%w: unknown audit actor", ErrInvalidInput)
	}
	identity, _ := json.Marshal([]string{string(a.subject.Kind), a.subject.ID, string(a.authority.Kind), a.authority.ID, a.holder})
	return string(a.subject.Kind) + ":" + digestAudit(string(identity)).String(), false, nil
}

// Callers supply occurrence time; only the database supplies recording time.
type auditContext struct {
	At    time.Time
	Team  Team
	Actor auditActor
}

type auditDigest struct{ sum [32]byte }

func digestAudit(value string) auditDigest { return auditDigest{sha256.Sum256([]byte(value))} }
func (d auditDigest) String() string       { return hex.EncodeToString(d.sum[:]) }
func (d *auditDigest) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	raw, err := hex.DecodeString(value)
	if err != nil || len(raw) != 32 {
		return fmt.Errorf("invalid audit digest")
	}
	copy(d.sum[:], raw)
	return nil
}
func (d auditDigest) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

type auditAdmission struct {
	AccountID string            `json:"-"`
	Via       auditAdmissionVia `json:"via"`
}
type (
	auditAdmissionVia string
	auditTeamCreation struct {
		AccountID string `json:"-"`
	}
)

type auditFirstSuccess struct {
	RunID string `json:"run_id"`
}
type auditAccountDeletion struct {
	AccountID string `json:"-"`
}
type auditRunDeletion struct {
	RunID string `json:"-"`
}
type auditApprovalDecision struct {
	RunID    string               `json:"-"`
	Node     auditDigest          `json:"node_digest"`
	Decision auditRequestDecision `json:"decision"`
}
type (
	auditRequestDecision string
	auditCancellation    struct {
		RunID string       `json:"-"`
		Node  *auditDigest `json:"node_digest,omitempty"`
	}
)

type auditSessionMint struct {
	AccountID string `json:"-"`
}

type auditCredential struct {
	Operation  auditCredentialOperation `json:"-"`
	Credential auditDigest              `json:"-"`
	Previous   auditDigest              `json:"previous_digest"`
}
type (
	auditCredentialOperation  string
	auditInvitationAcceptance struct {
		InvitationID string `json:"-"`
	}
)

type auditMutation struct {
	Reason    *auditDigest   `json:"reason_digest,omitempty"`
	SubjectID string         `json:"-"`
	Operation auditOperation `json:"operation"`
}
type (
	auditOperation string
	auditCheckout  struct {
		CheckoutID  string               `json:"-"`
		Outcome     auditCheckoutOutcome `json:"-"`
		AmountMicro int64                `json:"amount_micro,omitempty"`
		PaymentMode auditPaymentMode     `json:"payment_mode,omitempty"`
		EventID     auditDigest          `json:"event_id"`
	}
)

type (
	auditCheckoutOutcome string
	auditPaymentMode     string
	auditGrantKind       string
	auditThreeDS         string
	auditGrant           struct {
		GrantID        string         `json:"-"`
		Kind           auditGrantKind `json:"grant_kind"`
		AmountMicro    int64          `json:"amount_micro"`
		Reference      auditDigest    `json:"reference_digest"`
		Reverses       auditDigest    `json:"reverses_digest"`
		SessionID      auditDigest    `json:"session_digest"`
		ThreeDS        auditThreeDS   `json:"three_d_secure"`
		LiabilityShift bool           `json:"liability_shift"`
		Refill         bool           `json:"refill"`
	}
)

type auditHold struct {
	HoldID    auditDigest `json:"-"`
	Released  bool        `json:"-"`
	PaymentID auditDigest `json:"payment_digest"`
	WarningID auditDigest `json:"warning_digest"`
	NoFault   bool        `json:"no_fault"`
}
type auditCard struct {
	Reference   auditDigest        `json:"-"`
	Operation   auditCardOperation `json:"-"`
	AmountMicro int64              `json:"amount_micro,omitempty"`
}
type (
	auditCardOperation string
	auditTrust         struct {
		ReceiptID      string          `json:"-"`
		Before         auditTrustValue `json:"trust_before"`
		After          auditTrustValue `json:"trust_after"`
		StandingBefore auditStanding   `json:"standing_before"`
		StandingAfter  auditStanding   `json:"standing_after"`
	}
)

type (
	auditTrustValue      string
	auditStanding        string
	auditStandingRequest struct {
		RequestID   string            `json:"-"`
		State       auditRequestState `json:"state"`
		Tier        auditStanding     `json:"tier"`
		Standing    auditStanding     `json:"standing,omitempty"`
		HistoryTier auditStanding     `json:"history_tier,omitempty"`
	}
)

type (
	auditRequestState string
	auditInstallation struct {
		ReceiptID      string `json:"-"`
		InstallationID int64  `json:"installation_id"`
		PreviousTeam   Team   `json:"previous_team"`
		NewTeam        Team   `json:"new_team"`
	}
)

type auditTeamSettings struct {
	ReceiptID                     string           `json:"-"`
	MembersCanAddMachines         bool             `json:"members_can_add_machines"`
	PreviousMembersCanAddMachines bool             `json:"previous_members_can_add_machines"`
	ClaimRanking                  []auditClaimTier `json:"claim_ranking"`
	PreviousClaimRanking          []auditClaimTier `json:"previous_claim_ranking"`
	MaxChildrenPerRoot            int64            `json:"max_children_per_root"`
	PreviousMaxChildrenPerRoot    int64            `json:"previous_max_children_per_root"`
	HighTrust                     bool             `json:"high_trust"`
	PreviousHighTrust             bool             `json:"previous_high_trust"`
}
type (
	auditClaimTier      string
	auditRefillSettings struct {
		ReceiptID       string `json:"-"`
		Enabled         bool   `json:"enabled"`
		ThresholdCents  int64  `json:"threshold_cents"`
		AmountCents     int64  `json:"amount_cents"`
		WeekLimitCents  int64  `json:"week_limit_cents"`
		MonthLimitCents int64  `json:"month_limit_cents"`
	}
)

type auditRefill struct {
	RefillID       string `json:"-"`
	AmountCents    int64  `json:"amount_cents"`
	BalanceMicro   int64  `json:"balance_micro"`
	ThresholdCents int64  `json:"threshold_cents"`
}
type auditSecretRelease struct {
	RunID            string      `json:"-"`
	Name             auditDigest `json:"name_digest"`
	Pipeline         auditDigest `json:"pipeline_digest"`
	NodeID           auditDigest `json:"node_digest"`
	Generation       int64       `json:"generation"`
	CapabilityPrefix auditDigest `json:"capability_digest"`
	Holder           auditDigest `json:"holder_digest"`
}

type auditOIDCScrub struct {
	Rows    int64  `json:"rows"`
	KeyID   string `json:"digest_key_id,omitempty"`
	Version int    `json:"version"`
}

func (auditOIDCScrub) isAuditPayload() {}

type auditOIDCMint struct {
	RunID     string      `json:"-"`
	Node      auditDigest `json:"node_digest"`
	Audience  auditDigest `json:"audience_digest"`
	TokenID   string      `json:"token_id"`
	Subject   auditDigest `json:"subject_digest"`
	KeyID     string      `json:"digest_key_id"`
	ExpiresAt int64       `json:"expires_at"`
}

// safety: the login id is opaque and the decision is one of two words, so the row names no device or person.
type auditDeviceLogin struct {
	LoginID  string `json:"-"`
	Decision string `json:"decision"`
}
type auditSourceRelease struct {
	AccountID        string      `json:"-"`
	RunID            string      `json:"-"`
	CredentialID     auditDigest `json:"credential_digest"`
	Repository       auditDigest `json:"repository_digest"`
	NodeID           auditDigest `json:"node_digest"`
	Generation       int64       `json:"generation"`
	MachineID        auditDigest `json:"machine_digest"`
	CapabilityPrefix auditDigest `json:"capability_digest"`
}

// safety: a refused probe keeps the registered route and closed classes; the
// request path, body and the identifiers it named never reach the row.
type auditAccessRefusal struct {
	Window       int64  `json:"-"`
	Method       string `json:"method"`
	Route        string `json:"route"`
	Refusal      string `json:"refusal"`
	Credential   string `json:"credential"`
	Presentation string `json:"presentation"`
}

// safety: the summary counts refusals a team made past its per-window cap; it names no actor or route.
type auditAccessSuppressed struct {
	Window     int64 `json:"window_start"`
	Suppressed int64 `json:"suppressed"`
}

// These closed variants are the only audit inputs. Adding a kind requires a closed payload
// and its projection here; arbitrary attrs and caller prose cannot enter it.
type auditPayload interface{ isAuditPayload() }

func (auditAdmission) isAuditPayload()            {}
func (auditTeamCreation) isAuditPayload()         {}
func (auditFirstSuccess) isAuditPayload()         {}
func (auditAccountDeletion) isAuditPayload()      {}
func (auditRunDeletion) isAuditPayload()          {}
func (auditApprovalDecision) isAuditPayload()     {}
func (auditCancellation) isAuditPayload()         {}
func (auditSessionMint) isAuditPayload()          {}
func (auditCredential) isAuditPayload()           {}
func (auditInvitationAcceptance) isAuditPayload() {}
func (auditMutation) isAuditPayload()             {}
func (auditCheckout) isAuditPayload()             {}
func (auditGrant) isAuditPayload()                {}
func (auditHold) isAuditPayload()                 {}
func (auditCard) isAuditPayload()                 {}
func (auditTrust) isAuditPayload()                {}
func (auditStandingRequest) isAuditPayload()      {}
func (auditInstallation) isAuditPayload()         {}
func (auditTeamSettings) isAuditPayload()         {}
func (auditRefillSettings) isAuditPayload()       {}
func (auditRefill) isAuditPayload()               {}
func (auditSecretRelease) isAuditPayload()        {}
func (auditSourceRelease) isAuditPayload()        {}
func (auditOIDCMint) isAuditPayload()             {}
func (auditDeviceLogin) isAuditPayload()          {}
func (auditAccessRefusal) isAuditPayload()        {}
func (auditAccessSuppressed) isAuditPayload()     {}

func auditOneOf[T ~string](value T, choices ...string) bool {
	for _, choice := range choices {
		if string(value) == choice {
			return true
		}
	}
	return false
}

// Releases, mutations and deletion authorizations retain every occurrence.
// Other facts deduplicate by team, kind and subject in the committing transaction.
func (op *Operator) recordAudit(ctx context.Context, tx *storeTx, c auditContext, payload auditPayload) error {
	actor, accountActor, err := c.Actor.projection()
	if err != nil {
		return err
	}
	ev := BusinessEvent{At: c.At, Team: c.Team, Actor: actor}
	valid, repeat := true, false
	actorAllowed := c.Actor.system == ""
	switch p := payload.(type) {
	case auditMemoServed:
		actorAllowed = c.Actor.system == auditController
		ev.Kind, ev.SubjectID, ev.RunID = "memo_served", p.Attempt.String(), p.RunID
		valid = c.Team != "" && p.RunID != "" && p.Attempt != (auditDigest{}) && p.Receipt != (auditDigest{})
	case auditAdmission:
		actorAllowed = actorAllowed || auditOneOf(c.Actor.system, string(auditController), string(auditBreakGlass))
		ev.Kind, ev.SubjectID, ev.Account = BusinessEventAccountAdmitted, p.AccountID, p.AccountID
		valid = auditOneOf(p.Via, "signup", "waitlist", "invitation")
	case auditTeamCreation:
		ev.Kind, ev.SubjectID, ev.Account = BusinessEventTeamCreated, string(c.Team), p.AccountID
	case auditFirstSuccess:
		actorAllowed = c.Actor.system == auditController
		ev.Kind, ev.RunID = businessEventFirstRunSucceeded, p.RunID
	case auditAccountDeletion:
		ev.Kind, ev.SubjectID, ev.Account, repeat = "account.deleted", p.AccountID, p.AccountID, true
		valid = p.AccountID != ""
	case auditRunDeletion:
		ev.Kind, ev.SubjectID, ev.RunID, repeat = "run.deletion_authorized", p.RunID, p.RunID, true
	case auditApprovalDecision:
		actorAllowed = actorAllowed || c.Actor.system == auditController
		ev.Kind, ev.SubjectID, ev.RunID, repeat = "approval.decided", p.Node.String(), p.RunID, true
		valid = auditOneOf(p.Decision, "approved", "denied", "timed_out")
	case auditCancellation:
		actorAllowed = actorAllowed || c.Actor.system == auditController
		ev.Kind, ev.SubjectID, ev.RunID, repeat = "run.cancel_requested", p.RunID, p.RunID, true
		if p.Node != nil {
			ev.Kind, ev.SubjectID = "job.cancel_requested", p.Node.String()
		}
	case auditSessionMint:
		actorAllowed = c.Actor.system == auditBreakGlass
		ev.Kind, ev.Account, repeat = "session.break_glass", p.AccountID, true
		valid = p.AccountID != "" && c.Team != ""
	case auditCredential:
		actorAllowed = actorAllowed || c.Actor.system == auditController
		ev.Kind, ev.SubjectID = string(p.Operation), p.Credential.String()
		valid = auditOneOf(p.Operation, "token.minted", "token.rotated", "runner.enrolled")
	case auditInvitationAcceptance:
		ev.Kind, ev.SubjectID = "invitation.accepted", p.InvitationID
	case auditMutation:
		ev.Kind, ev.SubjectID, repeat = "team.mutated", p.SubjectID, true
		valid = validAuditOperation(p.Operation)
		switch p.Operation {
		case "WriteSecret", "RemoveSecret", "WriteGitCredential", "RemoveGitCredential", "ConfirmGitCredentialFor", "RegisterGitHubRunner":
			ev.SubjectID = digestAudit(p.SubjectID).String()
		}
	case auditCheckout:
		actorAllowed = p.Outcome == businessEventCheckoutOpened && c.Actor.system == auditController || p.Outcome != businessEventCheckoutOpened && c.Actor.system == auditPaymentProvider
		ev.Kind, ev.SubjectID = string(p.Outcome), p.CheckoutID
		valid = auditOneOf(p.Outcome, businessEventCheckoutOpened, businessEventCheckoutFailed, businessEventCheckoutExpired, businessEventRefillFailed) && auditOneOf(p.PaymentMode, "", "test", "live")
	case auditGrant:
		valid = auditOneOf(p.ThreeDS, "", "authenticated", "attempt_acknowledged", "attempted", "failed", "not_supported", "processing", "processing_error", "unknown", "required", "unavailable", "exempted")
		ev.SubjectID = p.GrantID
		switch p.Kind {
		case CreditGrantPaid:
			actorAllowed = c.Actor.system == auditPaymentProvider
			ev.Kind = businessEventCheckoutPaid
		case creditGrantReversal:
			actorAllowed = actorAllowed || auditOneOf(c.Actor.system, string(auditPaymentProvider), string(auditBreakGlass))
			ev.Kind = businessEventCreditReversed
		case CreditGrantFree:
			actorAllowed = actorAllowed || c.Actor.system == auditBreakGlass
			ev.Kind = BusinessEventCreditGranted
		default:
			valid = false
		}
	case auditHold:
		actorAllowed = actorAllowed || auditOneOf(c.Actor.system, string(auditController), string(auditPaymentProvider), string(auditBreakGlass))
		ev.Kind, ev.SubjectID = BusinessEventTeamFrozen, p.HoldID.String()
		if p.Released {
			ev.Kind = BusinessEventTeamUnfrozen
		}
	case auditCard:
		actorAllowed = c.Actor.system == auditPaymentProvider
		ev.Kind, ev.SubjectID = string(p.Operation), p.Reference.String()
		valid = auditOneOf(p.Operation, businessEventCardAdded, businessEventCardRefused, businessEventCardRefundDue)
	case auditTrust:
		actorAllowed = actorAllowed || c.Actor.system == auditBreakGlass
		ev.Kind, ev.SubjectID = BusinessEventBillingTrustChanged, p.ReceiptID
		valid = auditOneOf(p.Before, "", "granted", "revoked") && auditOneOf(p.After, "", "granted", "revoked") && validAuditStanding(p.StandingBefore) && validAuditStanding(p.StandingAfter)
	case auditStandingRequest:
		actorAllowed = actorAllowed || p.State != "open" && c.Actor.system == auditBreakGlass
		ev.Kind, ev.SubjectID = BusinessEventStandingRequested, p.RequestID
		if p.State != "open" {
			ev.Kind = BusinessEventStandingRequestDecided
		}
		valid = auditOneOf(p.State, "open", "approved", "declined") && validAuditStanding(p.Tier) && validAuditStanding(p.Standing) && validAuditStanding(p.HistoryTier)
	case auditInstallation:
		ev.Kind, ev.SubjectID = "github.installation_reclaimed", p.ReceiptID
		valid = NormalizeTeam(p.PreviousTeam) == p.PreviousTeam && NormalizeTeam(p.NewTeam) == p.NewTeam
	case auditTeamSettings:
		ev.Kind, ev.SubjectID = "team.settings_changed", p.ReceiptID
		for _, tiers := range [][]auditClaimTier{p.ClaimRanking, p.PreviousClaimRanking} {
			for _, tier := range tiers {
				valid = valid && auditOneOf(tier, tierHere, tierPersonal, tierActions, tierSelfHosted, TierCloud)
			}
		}
	case auditRefillSettings:
		ev.Kind, ev.SubjectID = businessEventRefillSettings, p.ReceiptID
	case auditRefill:
		actorAllowed = c.Actor.system == auditController
		ev.Kind, ev.SubjectID = businessEventRefillOpened, p.RefillID
	case auditSecretRelease:
		ev.Kind, ev.SubjectID, ev.RunID, repeat = "secret.released", p.Name.String(), p.RunID, true
	case auditStartupSealing:
		actorAllowed = c.Actor.system == auditController
		ev.Kind, ev.SubjectID, repeat = "secrets.startup_sealed", "startup", true
		valid = p.Source == "startup" && auditOneOf(p.Outcome, "success", "failed", "cancelled", "skipped") && p.Sealed >= 0 && p.AlreadySealed >= 0 && p.Unreadable >= 0 && p.PreviousKeyOnly >= 0
	case auditOIDCScrub:
		actorAllowed = c.Actor.system == auditController
		ev.Kind, ev.SubjectID = "audit.oidc_scrubbed", "oidc-v1"
		valid = p.Version == 1 && (p.Rows == 0 && p.KeyID == "" || p.Rows > 0 && len(p.KeyID) == 64)
	case auditOIDCMint:
		ev.Kind, ev.SubjectID, ev.RunID, repeat = "oidc.minted", p.Node.String(), p.RunID, true
		valid = p.Audience != (auditDigest{}) && p.Subject != (auditDigest{}) && len(p.KeyID) == 64 && p.TokenID != "" && p.ExpiresAt > 0
	case auditDeviceLogin:
		ev.Kind, ev.SubjectID = "device_login.decided", p.LoginID
		valid = auditOneOf(p.Decision, "approved", "denied") && p.LoginID != ""
	case auditAccessRefusal:
		// perf: one row per actor, route, class and credential kind per window bounds a probe loop.
		identity, err := json.Marshal([]string{actor, p.Method, p.Route, p.Refusal, p.Credential, strconv.FormatInt(p.Window, 10)})
		if err != nil {
			return err
		}
		ev.Kind, ev.SubjectID = "access.refused", digestAudit(string(identity)).String()
		_, routed := capability.LookupRoute(p.Method, p.Route)
		valid = routed && c.Team != "" && p.Window > 0 && auditOneOf(p.Refusal, "not_found", "team", "binding") &&
			auditOneOf(p.Credential, "account", "runner", "service", "operator", "local", string(capability.UnitTrigger), string(capability.UnitPlan), string(capability.UnitNode), string(capability.UnitEval)) &&
			auditOneOf(p.Presentation, string(capability.CredentialBearer), string(capability.CredentialSession), string(capability.CredentialConsole), string(capability.CredentialPeer))
	case auditAccessSuppressed:
		actorAllowed = c.Actor.system == auditController
		ev.Kind, ev.SubjectID = "access.refused_suppressed", strconv.FormatInt(p.Window, 10)
		valid = c.Team != "" && p.Window > 0 && p.Suppressed > 0
	case auditSourceRelease:
		ev.Kind, ev.SubjectID, ev.RunID, ev.Account, repeat = "git_credential.released", p.CredentialID.String(), p.RunID, p.AccountID, true
	default:
		valid = false
	}
	if !valid || !actorAllowed {
		return fmt.Errorf("%w: invalid audit payload or actor for kind", ErrInvalidInput)
	}
	if ev.At.IsZero() {
		ev.At = tx.now(ctx)
	}
	attrs, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	for _, value := range []string{string(ev.Team), ev.Account, ev.SubjectID, ev.RunID} {
		if strings.ContainsAny(value, "@\r\n\t ") {
			return fmt.Errorf("%w: audit identity must be an identifier", ErrInvalidInput)
		}
	}
	var id string
	if repeat {
		id, err = newCreditID("event")
		if err != nil {
			return err
		}
	} else {
		identity, _ := json.Marshal([]string{string(ev.Team), ev.Kind, ev.SubjectID})
		id = "fact:" + digestAudit(string(identity)).String()
	}
	var team any = string(ev.Team)
	if ev.Team == "" {
		team = nil
	}
	_, err = tx.execContext(ctx, `INSERT INTO audit_events (id,ts,team,account,kind,subject_id,actor,attrs,run_id,actor_is_account,subject_is_account)
 VALUES (?,?,?,?,?,?,?,?,?,?,CASE WHEN EXISTS(SELECT 1 FROM accounts WHERE id=?) THEN 1 ELSE 0 END) ON CONFLICT DO NOTHING`, id, ev.At.UnixNano(), team, ev.Account, ev.Kind, ev.SubjectID, ev.Actor, string(attrs), ev.RunID, boolInt(accountActor), ev.SubjectID)
	return err
}

func validAuditStanding(value auditStanding) bool {
	return auditOneOf(value, "", "New", "Established", "Trusted", "High", "Held")
}

func validAuditOperation(value auditOperation) bool {
	return auditOneOf(value, "PutActionsApproval", "RetryActionsDispatch", "RenameAuthorizedTeam", "CreateAuthorizedInvitation", "DeleteAuthorizedInvitation", "DeleteAuthorizedTeam", "RotateCredentials", "WriteSecret", "RemoveSecret", "WriteGitCredential", "RemoveGitCredential", "ConfirmGitCredentialFor", "PutAuthorizedGitHubTrigger", "DeleteAuthorizedGitHubTrigger", "PutAuthorizedGitHubAutomation", "DeleteAuthorizedGitHubAutomation", "ProcessGitHubDeliveryAgain", "SetAuthorizedGitHubExtraRepos", "SetAuthorizedTeamSettings", "membership.removed", "membership.role:owner", "membership.role:admin", "membership.role:editor", "membership.role:reader", "runner.metered", "runner.labels", "authority.revoked", "WriteCloudUpsizeEnabled", "WriteComputeLimits", "WriteWarmCapacity", "WriteSignUpSettings", "WriteStorageSettings", storageRetentionUpdateOperation, "WriteTeamStorageQuota", "WriteStorageQuota", "WriteStorageAllowance", "UnbindAuthorizedGitHubInstallation", "RegisterGitHubRunner", "RevokeGitHubRunner", "PauseAppSchedule", "ResumeAppSchedule", "githubConnectTx", "billingMutationTx", "CreateRunEventSubscription", "DeleteRunEventSubscription", "RotateRunEventSubscriptionSecret", "ReissueOperatorTeamAdmin")
}
