# Sparkwing dashboard

The Sparkwing dashboard is a [Next.js](https://nextjs.org) app that the Go
binaries embed and serve.

## Getting started

Run `bash bin/dev-start.sh` from the repo root. It starts the dashboard
backend on :4343 (the local controller `sparkwing dashboard open` starts, serving /api/v1/* off
~/.sparkwing/state.db) and `next dev` on :3100. The dev-only rewrite in
`next.config.ts` proxies /api/* to the backend, so UI edits hot-reload
without rebuilding the Go binary.

Open <http://localhost:3100>. Stop both halves with `bash bin/dev-stop.sh`;
after a Go change, `bash bin/install.sh && bash bin/dev-restart.sh`.

Pages live under `src/app/`, one directory per route. The dashboard home is
`src/app/page.tsx`.
Shared UI is in `src/components/`. Edits hot-reload.
Home shows a short setup guide while fewer than five runs are in its overview
window. Its empty attention state links to Runs.
Approved accounts without an active team see **Create your first team** before
Home or team pages send team-scoped requests. Creating a team selects it and opens
GitHub setup when the controller offers it. Accounts with existing memberships can
select one from the team menu. Waitlisted accounts keep their waitlist notice,
and operator sessions keep their existing access.
On the runs Activity view, closing a detail pane keeps the run list compact
until the pane finishes expanding, so row heights stay steady.
Unstarted runs show `Not started` and their queued creation time, when available,
across Activity, Overview, summaries and setup. They have no execution duration.
Pending and queued runs offer Cancel before execution begins. The run header
wraps its metadata and actions to keep controls reachable on phone screens.
The run-list toolbar also wraps at 375px, including Start a run. Runs show their
sealed trust class, including asserted runs that name the default branch.

The runs list shows loading rows until its first response arrives, so "No runs
yet" appears only after the controller answers with no runs. A read that outlives
its deadline says the controller did not answer and may be busy. Home, Runs and
Fleet skip a refresh while the previous one is still pending, and Home allows its
overview read 60 seconds. When a refresh fails, Home, Fleet, Queue, Capacity and
Crons show the error beside the last answer they had. A failed account or team
lookup shows its error in place of the page and is tried again every 5 seconds.

Run submission refusals show an explanation and remedy. Server errors in run
lists, details and submission show retry guidance, the support contact and the
response request ID, while keeping backend error bodies out of the page. A
repository access refusal links to Team > GitHub to connect or grant the repository. Unknown
sign-in refusals show a generic explanation with a support link. The login
page includes a main landmark and readable access-token summary text.

Run `pnpm test` for the dashboard's TypeScript unit suite, `pnpm run lint` for
ESLint, and `pnpm run build` for the production static export. Run `pnpm run
test:browser:install` once to cache Chromium, then `pnpm run test:browser` to
rebuild the static export and exercise the dashboard smoke suite. Failed
browser runs retain their trace, screenshot, video, and HTML report under
`test-results/` and `playwright-report/`; the hosted pre-commit gate uploads
those directories for 14 days when the browser suite fails. The gate clears
both directories before it starts and after it passes, and ESLint ignores
them. The suite runs
deterministic API fixtures against OS-assigned loopback ports; it needs no
controller, hosted secret, or Kubernetes cluster.
The browser suite checks run control geometry at 375px, cancellation before
start, repository refusal remedies, and login accessibility with axe against
the server-rendered page, including its expanded access-token form.

**Team > GitHub** is the guided repository setup. It reads push triggers and saved
permissions, combines the two owner approvals for GitHub Actions, and asks the
customer to confirm workflow and team settings that the API cannot inspect.
Existing workflows can be kept. **Team > Machines** starts with browser CLI
sign-in using `sparkwing login`. Team headers show the slug used by external
configuration with a copy button. The onboarding browser tests cover owner and
member access, invalid configuration, permission failures, and mobile axe checks.

`sparkwing run gate` runs the unit and full ESLint suites in parallel,
then the production build and browser smoke suite. Install the locked dashboard
dependencies before running the local gate; hosted CI runs `pnpm install
--frozen-lockfile` itself.

## How this ships

`next build` static-exports the dashboard to `web/out/`. `bash
bin/build-web.sh` copies that into `internal/web/next-out/`, which
`cmd/sparkwing` (the local controller) and `cmd/sparkwing-controller`
(the cluster controller) embed with `//go:embed all:next-out`.
`bin/install.sh` and the release workflow both run that script, so every
install and released artifact ships the current dashboard. A controller built
without that step still starts, and its dashboard pages answer 503 naming the
build step. Static export has no request lifecycle, so the page reads its
runtime config (version and login mode) from `/sparkwing-runtime.js`. Set
`SKIP_WEB_BUILD=1` on `bin/install.sh` to reuse the existing bundle when
iterating on Go code only.

When the controller requires sign-in, browser requests stay same-origin and
authenticate with the session cookie, and the shared navigation shows `Log out`
at its right edge. The local dashboard signs in with the one-time link that
`sparkwing dashboard open` prints and sends its session token as a bearer header.
Login, bootstrap, and logout forms require a same-origin CSRF token.
Unsafe `/api/v1/*` requests also send the session CSRF token in
`X-CSRF-Token`, which the controller checks against the cookie and the live
session. Page and API requests revalidate the session, so logout or
controller-side revocation takes effect on the next request. Immutable build
assets do not resolve a session.

Session cookies are always Secure `__Host-sw_session` and `__Host-sw_csrf`.
Browser login works over HTTPS or loopback (`localhost` or `127.0.0.1`), including
port-forwards and SSH tunnels. The client reads only the prefixed CSRF cookie.
See [Serving the dashboard over HTTPS](../docs/self-hosting.md#serving-the-dashboard-over-https).

## Learn more

Next.js itself is documented at <https://nextjs.org/docs>; this repo's
conventions for it are in `web/AGENTS.md`.
