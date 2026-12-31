# Explicit Cloud routing for one invocation

An explicit `sparkwing run PIPELINE --route cloud --profile NAME` captures
and inspects source locally, then uses the existing controller dispatch path
with the `class=cloud` runner selector. It sends no burst preferences and
requires no here owner or local execution controller. The machine-wide burst
path retains its existing behavior. The repository can still require local
execution.

The CLI accepts a Cloud profile for this invocation because the user selected
Cloud. Repository configuration still cannot authorize spending, requester
secret sources or untracked files. A repository Cloud preference would need a
new machine authorization contract, so this change uses invocation flags.
There are no SDK, controller API, wire or store changes.

## Customer-visible behavior

- `--route local|cloud` selects the route for one invocation, and `--profile NAME`
  and repository `allow_secret_files` apply with the explicit Cloud route. Cloud supports non-interactive foreground observation and
  `--detach`. Defaults remain local unless the machine opted into burst.
- Explicit Cloud selects Cloud immediately and fails when connection or
  upload fails. It never falls back to desktop work. Existing machine burst
  routing keeps here/machines preferences and pre-intake local fallback.
- Direct Cloud jobs use normal team credits and admission rules. They do not
  consume the machine's burst overflow allowance. The existing runner selector
  path already has this behavior through `pipeline trigger --runner cloud`.
- Interrupting direct Cloud observation leaves the run active. Cancel it
  explicitly with `sparkwing runs cancel --profile NAME --run ID`. Machine
  burst's attached owner still requests cancellation on interrupt.
- Requester secrets follow existing burst selection, scanning, masking and
  in-memory storage. Working-tree runs receive only team shared secrets.
  Direct Cloud has no here owner to restore requester values after a controller
  restart. If values are lost, a new submission must resolve them again.

GitHub Actions selects hosted or self-hosted execution per job using
[`runs-on`](https://docs.github.com/en/actions/how-tos/write-workflows/choose-where-workflows-run/choose-the-runner-for-a-job).
CircleCI selects the execution environment and compute size per job using
[executors and `resource_class`](https://circleci.com/docs/reference/configuration-reference/).
Those selectors do not describe workstation-first overflow. This change makes
explicit Sparkwing Cloud selection behave as a destination, while keeping
workstation-first overflow as a separate machine preference. Sparkwing's
requester-secret relay and restart behavior remain its existing contract.
