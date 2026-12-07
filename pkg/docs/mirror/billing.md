# Cloud billing

Cloud usage draws on a prepaid balance. A team buys credits with Add funds, and
can turn on automatic refill so a saved card tops the balance up before it runs
out. The billing page and `sparkwing billing balance` show the balance in
credits and its dollar value. Cloud work never runs on credit: when the balance
cannot pay for the next slice of a running job, the job stops.

Cloud size labels select a fixed allocation and its exact credit class: `sparkwing-2cpu`,
`sparkwing-4cpu`, `sparkwing-8cpu`, `sparkwing-16cpu`, `sparkwing-32cpu` and
`sparkwing-64cpu`. Each label bills its corresponding core class; an unpriced
class cannot be awarded. Without a size label, Cloud uses `sparkwing-2cpu`.
The `sparkwing-` prefix is reserved for Cloud. Requiring a Cloud size label
selects a fresh, isolated Cloud pod. Self-hosted, personal and pool runners use
other labels for their own sizes and cannot advertise Cloud labels.
A GitHub App push requiring a Cloud size needs credits at intake. An unfunded
push records a terminal run that did not start. Adding credits later does not
start that delivery's run. Use Run now after funding.

A store can switch once from test to live payment mode using `--payment-mode`
at controller startup, after draining test work. The first live start persists the switch;
restarting live preserves it. Switching from live to test is refused, including
after team deletion. Live balances, standing, limits, refills and payment decisions
use only live records. Test rows remain in the store for history; they never fund
live work. The switch forgets each team's test Stripe customer and disables
automatic refills; add a live card and opt in again to use live refills.

## Test-to-live cutover runbook

The controller and the hosted checkout service (`--billing-url`) each set a
Stripe mode: the controller with `--payment-mode`, the service with
`BILLING_LIVE`. Every checkout-service call carries the controller's mode in
the `Sparkwing-Payment-Mode` header, and every answer carries the service's.
The service refuses a call in the other mode before it calls Stripe, and the
controller refuses an answer naming another mode or no mode, including a
refusal. Add funds, card setup and portal requests fail at once without a
`checkout_misconfigured` alert; the owner can try again. Only the background
refill and refund workers emit that alert, once per misconfiguration, naming
`payment_mode`. An absent alert does not prove the pairing is correct. A
refill or refund is retried with backoff
for up to six hours; after that the refill closes as `checkout_unavailable`
and the refund is listed as failed for the operator, so finish the cutover
well inside that window.

The controller's switch to live is one-way. The first start with
`--payment-mode live` that passes the drain check commits it, and every later
start in test mode is refused. Every cutover step before that start can be
undone by returning the checkout service to test mode.

### Before the cutover

1. Run a controller and checkout service that both send the
   `Sparkwing-Payment-Mode` header, still in test mode. Deploy the checkout
   service first, then the controller. A newer controller refuses an older
   service's answer, which names no mode, after that service may already have
   called Stripe.
2. Confirm the checkout service's deployment path accepts `BILLING_LIVE=true`.
   Change any deploy preflight that pins test mode now. Otherwise the
   controller can go live while the service cannot follow, and every payment
   page, refill and refund fails until it does.
3. In the live Stripe account:
   - Create the webhook endpoint for `https://<controller host>/webhooks/stripe`
     with these events: `checkout.session.completed`,
     `checkout.session.async_payment_succeeded`,
     `checkout.session.async_payment_failed`, `checkout.session.expired`,
     `setup_intent.succeeded`, `payment_intent.succeeded`,
     `payment_intent.payment_failed`, `payment_intent.requires_action`,
     `refund.created`, `refund.updated`, `refund.failed`,
     `radar.early_fraud_warning.created`, `radar.early_fraud_warning.updated`,
     `charge.dispute.created` and `charge.dispute.closed`.
   - Create the checkout service's restricted key (`rk_live_`) with Write on
     Checkout Sessions, Customers, PaymentIntents, Refunds and Customer portal,
     and Read on PaymentMethods. Refills list a customer's payment methods when
     the customer has no default card.
   - Create the controller's `stripe-api-key` as a restricted key (`rk_live_`)
     with Read on PaymentIntents and Charges, which settlement reads.
   - Save the customer portal configuration with payment method updates on.
4. Prove those permissions in test mode. Create `rk_test_` keys with the same
   permissions, run both services on them, and complete Add funds, a card
   setup, a refill on that saved card and a refund. A missing permission
   makes Stripe refuse the call, and the controller closes the refill as
   refused.
5. Rotate the credentials listed under
   [Credentials to rotate](#credentials-to-rotate). Keep the Stripe test key
   and the test webhook secret until step 5 of the cutover; a refused live
   start needs them to run the controller in test mode again.

### Cutover

1. Stop new test work and let awarded work finish or cancel it. Let test
   refills reach a final provider result.
2. Switch the checkout service to live: `BILLING_LIVE=true` and its live
   restricted key. The test controller's calls are now refused and retried,
   so no page opens and nothing is charged. To back out, return the service
   to test mode.
3. Restart the controller with `--payment-mode live`, its live
   `stripe-api-key` and the live endpoint's `stripe-webhook-secret`. If
   startup refuses with "drain metered work before switching to live; see the
   cutover runbook", nothing is committed: return the checkout service to test
   mode, restart the controller in test mode, finish draining and start again
   at step 1. A live start that succeeds commits the switch, and test mode
   cannot return.
4. Verify:
   - The checkout service's `sparkwing-cloud listening` line shows `"live":true`.
   - Check for `alert=checkout_misconfigured` from background refills and
     refunds. Page requests emit none, so log silence alone does not verify
     the pairing.
   - Add funds opens a Stripe page whose session id starts with `cs_live_`.
   - A $10 live payment reaches the balance through the live webhook. Keep it
     as live credit, or refund it in the Stripe dashboard: the controller takes
     the credits back when the live `refund.created` event arrives.

   If a check fails, stay in live mode and stop payment activity: restart the
   controller in live mode without `--billing-url`. It then opens no payment
   pages and sends no refills or refunds, and it still settles webhooks for
   payments already made. Fix the configuration, restart with `--billing-url`
   and verify again.
5. Revoke the Stripe test key and the test webhook secret.
6. Announce live payments. Owners add live funds, save a live card and turn
   automatic refill on again if they use it.

The switch commits before requests or background workers start. It restarts
storage accounting at the cutover instant, so time spent in test mode cannot
become a live debit. Later live starts preserve the accounting watermarks.

Operator free grants require an explicit idempotency key. A mistaken free grant
can be corrected with a negative reversal naming its reference. Corrections
cannot take back more than that grant, and cannot reverse paid credits.

### Credentials to rotate

Replace each credential, and revoke the old value, before announcing live
payments:

- CLI profile tokens, including user tokens (`swu_`).
- Controller, operator and API tokens, and the bootstrap admin token.
- The checkout bearer: the controller's `billing-token` credential and the
  service's `BILLING_CHECKOUT_TOKEN`, rotated together.
- OAuth client secrets and the GitHub App webhook secret, if either was ever
  exposed.
- Cloud provider and CI credentials.
- The Stripe test key and test webhook secret, revoked in step 5 of the
  cutover once the controller runs live.

## Standing

Standing caps how much Cloud capacity a team can use at once and how long one
job may run. Payment history alone caps its automatic refills; see
[Automatic refill](#automatic-refill).

| Policy | Concurrent Cloud vCPU | Maximum duration per job | History requirement | Prepaid balance backing this standing |
| --- | ---: | --- | --- | ---: |
| New | 8 | 4 hours | Saved card, no payment yet | $5 |
| Established | 32 | 4 hours | First payment | $20 |
| Trusted | 128 | 6 hours | At least $50 paid and 30 clean days | $100 |
| High | 512 | 6 hours | At least $500 paid and 30 clean days, or operator grant of standing. More capacity is available by request. | None; prepaid funds never back High |
| Held | 0 new admissions | Running Cloud work receives a durable cancellation | Dispute, early fraud warning, operator hold or revoked standing | An active hold takes precedence over prepaid funds |
| Launch admission | Automatic admission stops at 100 admitted accounts. Further signups join the waitlist until an operator admits them. An account named in `--operator-accounts` is admitted at its next sign-in. | | | |

Standing is the higher of the history tier and the tier backed by the current
prepaid balance. Prepaid funds raise standing at most one tier above the
history tier and never above Trusted. A first payment earns Established
history, so prepaying alone reaches Trusted at most. High needs $500 paid and 30
clean days, or an operator grant of standing, whatever the balance. Add funds
and automatic refills both count as payments.

A hold restarts the clean days when it is placed and again when it is released.
An operator hold that the operator who placed it releases as "no fault found"
counts as if it never happened. Dispute, fraud-warning and other automatic holds
always restart the count.

A job's maximum duration counts from its first Cloud award, including any time
it waited for capacity. A job that reaches the limit before an award could start
it fails with `job_duration_limit` and the error starts `job never started`.

Adding funds raises standing in the settlement transaction. Spending the
balance can lower its balance-backed tier; payment history stays.

Admissions include resources already awarded and reserved for jobs that have
not started. A job larger than its standing's capacity is refused immediately
with the standing named. Each Cloud award carries a hard deadline. Renewal
cannot extend it. Reclaiming a job keeps its first Cloud admission clock. A
later standing change does not shorten a running job's awarded deadline. The
launcher passes over teams without standing capacity so other teams can
receive work. Local and self-hosted placement does not consume Cloud standing
capacity or receive a standing deadline.

A team owner can contact us for High standing, higher limits or larger payments
from the billing page or with
`sparkwing billing request-tier --profile cloud --tier high --message <text>`, with a message of
up to 1,000 characters (Unicode code points). A team has at most one open
request. The request reaches the operator console's standing
queue with the team's standing, payment history and message. The operator
approves it by granting standing or declines it with a reason. Each decision
names the request it reviewed and is refused once that request is no longer
open, so a stale or retried decision never resolves a later request. Both decisions
are audited, and the billing page and `sparkwing billing standing` show the
outcome. High-standing teams can also send requests. Describe the payment size
or limits needed in the message so the operator can contact you. Granting High
standing does not raise the maximum per payment.

New accounts receive no automatic free credits. Operators retain the per-account
credit grant action.

## Add funds

Team owners buy credits from the console billing page. Add funds opens a Stripe
Checkout page, and the credits land when the controller receives Stripe's
signed webhook for the paid checkout. The billing page also saves a card through
a Stripe setup page; a saved card is what automatic refill charges.

Checkout and card setup refuse session IDs whose `cs_test_` or `cs_live_`
prefix disagrees with the controller's `--payment-mode`. Every checkout-service
call, including refills and refunds, also requires the service's `BILLING_LIVE`
to match that mode; see the [cutover runbook](#test-to-live-cutover-runbook).
If a payment page cannot open, check that the checkout service's Stripe mode
and credentials match the controller's, correct the service configuration, and
retry the same request.

Stripe holds every card detail. Sparkwing stores no card brand, last four digits,
fingerprint, payment method ID or payer email. Per team it keeps only the Stripe
customer ID and when a card setup last completed, plus the checkout, payment and
refund IDs, amounts, modes and statuses its credit ledger needs. Once a team has
added a card, the billing page's Manage card button (`POST /api/v1/team/billing/portal`)
opens Stripe's customer portal, where owners view, replace or remove it.
Automatic refill charges the customer's default payment method in Stripe. When
a card is set up, the controller passes the team owner's email to Stripe for its
receipts without storing it.

Each Add funds payment and automatic refill is at least $10, so card fees stay
a small share of it, and at most $1,000, at every standing tier including High.
Other amounts are refused before a payment starts. Use
the billing page contact request, or `sparkwing billing request-tier --profile cloud --tier high --message <text>`, to ask about larger payments. The request reaches the
operator console queue.

Every Add funds checkout asks Stripe to request 3-D Secure. Stripe can still
complete a payment without authentication, for example when the card or issuer
does not support it or authentication fails to run. The controller records the
result Stripe reports on the settled charge, or none, with the paid checkout
and its audit event; it does not refuse a payment by its result.

Checkout and saved-card setup requests require an idempotency key. Retry an
interrupted request with the same key. The controller retains its reservation
after a provider failure and returns the saved page after completion. Changing
the request under that key conflicts. An expired page requires a new key.

Each team can reserve 20 Stripe Checkout Sessions in a rolling hour, shared
by Add funds and saved-card setup. Retries with the same idempotency key count
once. Failed provider requests retain their reservation and count toward the
limit because the provider may already have created the session. The controller
refuses the next new session with `rate_limited`, current usage and a retry
delay. Contact support if your team needs more. The billing portal and automatic
refills do not create Checkout Sessions and do not use this allowance.

## Automatic refill

Automatic refill is off until an owner turns it on, and turning it on needs a
saved card. The owner sets a threshold and a refill amount: when the balance
falls below the threshold, the controller charges the saved card the refill
amount, between $10 and $1,000. The owner can also set a weekly and a monthly limit on refills;
zero means no limit.

Set refills on the console billing page, with `sparkwing billing refill`
(`--enable` or `--disable`, `--threshold <dollars>`, `--amount <dollars>`,
`--week-limit <dollars>`, `--month-limit <dollars>`), or with
`PUT /api/v1/team/billing/refill`. Settings take effect when their update
commits.

Refills are capped by the team's paid history alone, so a stolen card cannot buy
much compute before its owner disputes the charge. The prepaid balance never
raises these caps. Refills use the history tier's payment and clean-day requirements
listed above. An operator grant of standing
gives the High caps. Teams that outgrow these caps use the contact request for
higher limits.

| Refill history | Largest refill | Refills per day | Refill total per week |
| --- | ---: | ---: | ---: |
| New | $50 | 1 | $100 |
| Established | $200 | 2 | $500 |
| Trusted | $1,000 | 3 | $3,000 |

High still has the $1,000 maximum per payment and uses the team's own weekly
and monthly limits.

The controller checks for due refills every 30 seconds and keeps at most one
refill in flight per team. It opens a refill only after checking, in the same
transaction, that refills are on, no failed refill blocks them, the team has no
hold, the balance is below the threshold and the refill fits every limit. The
refill fixes its amount and Stripe customer when it opens. The controller then
makes one call that creates and confirms the off-session payment, with the
refill's id as Stripe's idempotency key and in the payment's metadata. Until
the payment settles, every pass rechecks the same eligibility, setting the
refill's own reservation aside, and repeats that same request under the same
key, so a crash or a lost answer never charges twice. A call the checkout
service does not answer, or answers with a 5xx or 429, is repeated on the next
pass, then after waits that double from 30 seconds up to 30 minutes; one it
still cannot answer 6 hours after the first failure closes as
`checkout_unavailable`. A refusal about how the two services are paired is
retried the same way, because it is an operator slip rather than a fact about
the team: a 401 (the `billing-token` credential and the service's
`BILLING_CHECKOUT_TOKEN` differ), a 404 (`--billing-url` does not name the
service) or a 421 (the service's `BILLING_DEPLOYMENT` is another deployment,
or its `BILLING_LIVE` another Stripe mode). The first one logs
`alert=checkout_misconfigured` naming the likely cause and its `retry_limit`, once
until a call is answered again, and fixing the pairing within 6 hours affects no
team. An answer naming another Stripe mode or no mode is also a
misconfigured pairing, whatever its HTTP status. Only an answer with the
matching mode can make another refusal final, such as an amount outside
the bounds, another team's Stripe customer (403) or a request Stripe refused
(422), and closes the refill as `checkout_refused` without another call. Either
failure logs `alert=checkout_failed` for the operator and stops refills the way
a decline does, and the owners get one email saying automatic refills stopped. A refill
the team is no longer eligible for, for example because refills were turned off
or the team's Stripe customer changed, is withdrawn without another call; a payment an earlier call made is
still credited. A refill that nothing settles within 23 hours is closed
as expired and the next one starts fresh; a payment that settles later is still
credited. Credits settle only from Stripe's signed webhook, which names the
refill in its metadata, through the same path as Add funds: the same
fraud-warning handling, refund ordering and standing update apply.

Every open refill and every refill payment counts against the limits, whether
granted, declined, refused or refunded. A refill the checkout service answered
as charged keeps counting after it is withdrawn or expires. A refill that closes
without a payment, such as one with no card or one that expired uncharged, does
not. Runbook: a charge whose answer was lost is known only from its webhook, so
if its refill is withdrawn or expires first, the next refill can pass a limit
by that one payment; refund the extra payment in Stripe. A refill that would
exceed a team limit or a cap is not made. The credits run down and Cloud work stops at zero; the
billing page names the limit that stopped the refill (`refill.limit` in
`GET /api/v1/team/billing`).

A refill that needs the cardholder to authenticate closes as failed with
`authentication_required`, whether the checkout service's answer or a signed
webhook reports it first. A refill the card declines, or that asks for authentication, is recorded with
its decline code, and the team's owners receive an email asking them to update
the card with Manage card. A refill that cannot be created because the Stripe
customer has no card, for example after the card was removed in Stripe's portal,
closes as `no_card` and notifies the owners the same way. A refill that an early fraud warning named before it
settled is refused, refunded in full and holds the team. Either way no further
refill starts until an Add funds payment succeeds or a new card setup completes;
changing the card in Stripe's portal or changing the refill settings does not
restart them. The balance runs
down as usual. A delayed failure from a refill opened before a successful Add
funds payment does not block refills again. A failure from a newer refill does.

## Metering

Controller-verified Cloud memo hits have zero billed job seconds and zero job compute cost, with no
60-second minimum, when their single billable interval lasts at most 60 seconds.
Longer intervals bill normally for their elapsed time, including the job minimum.
The controller records a served memo hit in the same
transaction that copies its output for the current job attempt. Settlement
verifies the controller-only audit fact, that receipt, the source memo and the copied records before refunding
reserved or checkpointed charges. A reported outcome or skip header alone never
waives billing. Attempt usage, compute intervals and the served-hit event remain
recorded. Jobs skipped by a user condition (SkipIf), jobs that execute a body,
retries and partial runs keep normal billing and the job minimum. Cloud-hosted
orchestration and storage remain separately billed.

Cloud work defaults to 60-second prepaid slices. On a hosted PostgreSQL
controller, set `SPARKWING_HOSTED_SLICE_SECONDS` to `60`, `120`, or `180` at
startup. A metered Cloud job with ordinary placement tries to reserve the
configured slice at admission. Only the job's direct execution heartbeat with
matching start-time billing provenance attempts to keep that much prepaid time
ahead of usage. If the balance cannot cover the preferred slice, the controller
tries 60 seconds. A later heartbeat can return to the preferred slice when the
balance allows it. Overflow jobs and owner, plan, trigger, and evaluation
renewals keep the 60-second billing slice. Launcher preparation keeps its
60-second lease cap and renewal target. SQLite and customer-hosted work keep
their existing behavior. Startup rejects unsupported values on both databases.

| Slice | Default 2-core rate | Default 4-core rate |
| --- | ---: | ---: |
| 60 seconds | 540,000 micro-credits | 1,080,000 micro-credits |
| 120 seconds | 1,080,000 micro-credits | 2,160,000 micro-credits |
| 180 seconds | 1,620,000 micro-credits | 3,240,000 micro-credits |

Settlement refunds unused prepaid
time above the existing 60-second job minimum. If a host disappears, settlement can charge
through the last lease expiry. With a full funded lease, job hosts ordinarily
renew about every 20, 40, or 60 seconds when the selected slice is 60, 120, or
180 seconds. A fallback lease reaches at most 60 seconds. The natural execution
lease cap is three minutes, independent of the prepayment setting. If the
cancellation watch fails, cancellation is observed on the next successful
renewal. A dead host's lease can last for the funded lease duration after the last
renewal, followed by up to one 10-second reaper interval when the controller is
healthy. The execution lease also respects credential and cancellation
deadlines. The run, trigger, and job cancellation grace is five minutes,
subject to the lease's earlier bounds. The funding-stop drain is at most
60 seconds, and Kubernetes gets its separate 60-second allowance.

Admission reserves the first slice
from the balance; a job whose first slice the balance cannot cover is refused
with "out of credits", naming the balance and what the slice needs. Each lease
renewal charges the time used, at least the job minimum, and reserves one
slice past the time used in the same transaction, so the slice admission
reserved also pays the minimum the first renewal charges. A metered lease never runs past its funded horizon. When the
balance cannot pay for even 60 seconds of funded time ahead, the renewal records
the stop and cancels the metered job in the same transaction. A hold records
its drain deadline with the financial obligation. The next renewal applies
that deadline and cancels the metered job. The reason names the shortfall or hold
and what resolves it. The owner and keeper stop execution when they receive that
cancellation. The lease ends at the earlier of its paid horizon and a drain deadline at most 60 seconds away. The host kills the SDK
process tree at that bound, including commands that ignore cancellation, and
asks DinD to kill its containers within the same stop budget. SDK cancellation
and cleanup share the time remaining under the bound. The launcher tears down
the pod at the funded bound while it is reachable. During a launcher outage,
Kubernetes Jobs enforce the last funded duration plus at most an extra
60-second allowance, with zero termination grace. Their clock starts at Kubernetes
StartTime, so the pod can also outlive the funded bound by its activation-to-start
delay, which has no fixed upper bound. This extra runtime is never charged to
the customer. Only an acknowledged renewal extends the funded deadline.
Renewals cannot move a funding stop's deadline. Lifting the hold or adding
funds does not resume the stopped job.
Billing checkpoints retain their last recorded time across controller restarts
and backward clock steps. Time that was not recorded before a restart is not
reconstructed or charged while the wall clock catches up.
If the restored billing clock is more than one minute ahead of wall time, the
controller logs a startup warning. Leases and billing time stay at that floor
until wall time catches up.
Final settlement refunds the unused part of the last slice. A later Cloud award
can start if the remaining balance covers its first slice and the team has no
hold. A funding refusal alone does not hold the team.

When a funding stop or hold stops a metered job, only that job stops. The run's
owner keeps orchestrating, and independent unmetered jobs continue. Normal
dependency settlement decides which descendants can run. When it stops the
run's owner itself (a trigger or plan running on Cloud), the whole run stops,
including jobs on customer-owned runners, because its orchestrator has stopped.

Retained storage past the free allowance is charged in full at the published
rate, even when that takes the balance negative, like a clawback. A hold does
not pause the charge. The next Add funds covers the negative balance, and while
the balance is zero or below the team cannot grow its storage past the free
allowance or start new Cloud work.

## Holds

A hold stops new Cloud admissions and records cancellation and a drain deadline
for active metered work in the same transaction. Running Cloud work stops when
the owner or keeper receives the cancellation, or when its funded lease expires
if the controller connection is lost. A longer prepaid slice can leave a silent
host running longer after a hold or revocation. When the controller first sees
a heartbeat after the drain, it records the stop, expires the lease, and bills
the job through the moment it refuses renewal. During a launcher outage, Kubernetes
allows at most an extra 60-second allowance plus the delay between Job activation
and Kubernetes StartTime beyond the last funded deadline. That start delay has
no fixed upper bound. The customer is never charged for this extra runtime.
Releasing the hold before the next
heartbeat still leaves that cancellation in place. Start a new run after the
hold is resolved. Unmetered jobs continue when their run's owner remains active.
A hold has one of four causes:

- an operator hold, placed from the operator console;
- an open payment dispute;
- an early fraud warning on one of the team's payments;
- revoked standing.

Each refusal and notice names the hold and points at support. A lost dispute
keeps its hold until an operator releases it. A won dispute, or a closed
warning dispute, releases its hold.

## Refunds, disputes and stolen cards

Any card payment can be refunded or disputed after its credits are spent. The
clawback takes the credits back even when that leaves the balance negative, and
a negative balance blocks new Cloud work until the team adds funds.

The controller's `--payment-mode` configures both provider verification and the
store's ledger mode. Provider events must match that mode. Empty mode disables
settlement. Stripe refund objects omit `livemode`, so refunds use the signed
event envelope's mode. `refund.created`, `refund.updated` and `refund.failed`
settle each refund by its ID. `charge.refunded` is acknowledged without a
ledger effect because its charge total repeats those individual refunds.

Each controller store holds a random payment deployment id, created once at
first start and never changed by configuration, so renaming the controller's
host leaves its in-flight payments its own. The controller logs it at start as
`payment deployment`, and the checkout service's `BILLING_DEPLOYMENT` must be
set to that value; a reset or restored store with another id breaks the pairing
until it is updated. The checkout service stamps that id as
`metadata[sparkwing_deployment]` on every Checkout Session, setup intent,
payment intent and customer it creates for the controller. Deployments that
share one Stripe account each receive the other's events at `/webhooks/stripe`.
After checking the signature, and before any Stripe read or store write, the
controller classifies each event once:

- An object stamped with another deployment is foreign: acknowledged with 204,
  never read from Stripe or settled. If this controller recorded that object,
  the mismatch is an integrity fault instead: it is logged at error level with
  `alert=payment_ownership_conflict`, answered with a 500 so Stripe retries, and
  never settled.
- An object stamped with this deployment, or one that resolves to a checkout,
  page, intent or refill this controller recorded, is local and settles. An
  unstamped refund, dispute or fraud warning whose payment is not recorded yet
  is local only when its payment intent carries this deployment's stamp. A
  refund, dispute or warning is then kept against its payment until its payer
  becomes known.
- An unstamped event that resolves to nothing is acknowledged. Card setup pages
  and Add funds payment intents settle through another object, so their other
  events are acknowledged too.

Card setup and Add funds pages are correlated by their Checkout Session, which
exists before payment. A completed card setup binds its verified setup intent to
the page's team. If setup completion arrives first, the controller keeps its
verified facts and saves the card when the page binds that intent. A refill's payment intent carries `purpose=card_refill` and
settles on its own events. Unsigned and badly signed requests are refused.

Stripe Radar handles card fraud. Sparkwing does not recognize a card across
teams, so abuse of one card across many teams is stopped by a Radar rule or by
the operator by hand.

An actionable early fraud warning on a payment this controller settled holds the
team whose payment it names, and no other. Sparkwing treats a settled 3-D Secure result of
`authenticated` as protected. The warning leaves that payment's credits frozen
under its hold and queues no refund. `attempt_acknowledged`, missing results and
all other results are unprotected. For those payments, the warning takes back
the credit even when that leaves the balance negative and queues a full refund
unless Stripe already returned it. The controller stores the authentication
result in `three_d_secure` and its protection decision separately in
`liability_shift` when the payment settles. This decision follows Sparkwing's
warning policy. Stripe's authentication result does not prove liability
protection in every case. Neither stored value changes on replay or gets read
from Stripe again when a warning arrives. A warning that arrives before its
payment settles refuses an unprotected payment, which grants nothing and is
refunded. A refused payment raises the
`card_payment_refused` alert, and each submitted refund raises `card_refund`.
Refund submissions with `succeeded` or `pending` status log at info. Failed or
canceled submissions retain warn logs, and checkout service failures log at error.

Refunds, lost disputes and fraud warnings are kept against their payment
whatever order Stripe delivers them in. A pending payment retains each reversal
obligation. Settlement applies those obligations in the transaction that grants
the credit, using the stored protection decision for warnings. A refused
payment has no granted credit to reverse. All reversals together take back at
most the original grant. Only actual refunds count toward a queued refund
already being paid. A replay of a signed event is recognized by what Stripe
signed, not by the 3-D Secure result read from Stripe afterwards.
All events and refund responses for one payment serialize before reading its
payer or outcomes. A refund response binds only the provider's refund ID to the
queued refund. Verified callbacks supply its amount and outcome, including
when an earlier partial refund leaves less than the original payment to return.
The worker refunds under the payment as its idempotency key, so a call that
fails before Stripe answers repeats the same refund, with the same backoff as a
refill. A refund Stripe reports failed or canceled is not retried, and neither
is one the checkout service refuses or still cannot answer 6 hours after the
first failure, which also logs `alert=checkout_failed`: the operator console
lists it on the team under Refunds Stripe did not make, and the operator
returns the money in Stripe. Runbook: a refund marked failed this way may still
have been made, if Stripe refunded before an answer was lost, so check the
payment's refunds in Stripe before refunding by hand; a second refund of the
same payment fails with `charge_already_refunded` and moves no money.
The team's owners get one email saying the refund of that amount for the payment
on its date could not be completed and that Sparkwing will follow up. A
terminal refund outcome survives a later pending delivery, and a conflicting
terminal outcome is refused, except that Stripe may fail a refund it reported
succeeded. That case logs `alert=refund_failed_after_success` at error level
with the mode, refund, payment and amount, and no console view lists it.
Runbook: open the payment in Stripe, confirm the refund failed and no later
refund returned the money, then refund it by hand and tell the team's owners.

Team deletion never waits for money to finish moving. Purge removes operational
data, refill settings and the team's Stripe customer ID, retaining the team id
as a tombstone. Sparkwing holds no card details to scrub. Checkouts,
payments, refunds, grants, charges, holds and their payer association survive.
Late settlements, refund callbacks and fraud warnings continue to reconcile after
purge under the same exclusive team lock used by other financial mutations.
