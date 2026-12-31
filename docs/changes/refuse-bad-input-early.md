### Fixed

- **api:** Text log search refuses a `since`, `limit` or `max_matches` it cannot read
  `GET /api/v1/runs/grep` and `GET /api/v1/runs/{run}/logs/search` with `q`
  ignored such a value. `since=7d` searched all time and answered 200. Both
  routes now answer 400 `bad_request` with the parameter and its value. Write
  seven days as `168h`. A large `limit` is still lowered to the maximum.
- **api:** A request body over a route's size limit answers 413 instead of 400
  The code is now `payload_too_large` and `details.limit_bytes` gives the limit.
  The old answer was `bad_request` with "invalid engine request body". This
  covers the controller routes with a 4 MiB limit, such as plan submission and
  GitHub App triggers. It also covers the routes with a 16 KiB limit:
  `POST /api/v1/runners/github/exchange`, `POST /api/v1/auth/device` and its
  `step-up`, `token`, `cancel`, `lookup`, `approve` and `deny` routes.
- **api:** A schedule registration that declares one schedule twice answers 400
  It answered 500 with "request failed". The refusal now names the pipeline and
  the schedule.
- **api:** A GitHub App trigger for a repository named `.` or `..` answers 400
  Sparkwing asked GitHub for that repository and answered 404.
- **api:** Refused requests say which value is wrong and what is accepted
  This covers `after`, `limit` and `max_age`, and a schedule selector that
  matches more than one schedule.
- **config:** A refused setting says which entry or term is wrong
  This covers `admission.budget`, `cache.max_bytes`, `runner.repos`, workload
  classes and branch patterns. `runner.repos` gives the position of the entry and
  not its text, because a pasted URL can hold a credential.
- **errors:** Stored-state refusals name the record at fault
  Billing refusals name the reservation and the interval. The OIDC audit upgrade
  names the audit event. Version index refusals name the release or SDK. Source
  checkout refusals name both commits or the damaged file.
