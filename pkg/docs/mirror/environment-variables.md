# Environment variables

This reference covers the process environment registry and external environment
reads. The documentation check combines `procenv.Registry` with source reads,
including injected `os.Getenv` calls and environment slices. Registry entries
include emitted runtime values, inherited tool settings and rejected transports.
A variable remains documented while either owner uses or classifies it.

Hosted execution sets `TMPDIR`, `TMP` and `TEMP` to private temporary storage
under the hosting state home. The host removes it when execution ends, so
detached runs survive removal of the submitting shell's temporary directory.
These names remain tool variables. Explicit job settings can override them.

Kinds:

- **configuration**: an operator or user sets it. Each has a flag or config
  equivalent where one exists, and its page says which wins.
- **runtime**: Sparkwing sets it in the environment of pipeline code or a
  job process; pipeline code may read it, and setting it by hand is not
  supported.
- **plumbing**: an internal process input. Some entries still belong to
  execution paths being replaced by the rewrite. Do not set them.
- **test**: only the test suites set it.
- **other tools**: a name another tool defines, which Sparkwing reads as that
  tool documents it.
- **undecided**: an operator knob without a page yet; each one waits on a
  decision to document it or remove it.

The services (`sparkwing-controller` and
`sparkwing-runner`) read most settings from flags and their secrets from
the files in `--credentials-dir`. Both also read `SPARKWING_HOME` for their
state, and the runner reads `SPARKWING_CONFIG`. A native runner service that
`sparkwing runners add` installs records the resolved `SPARKWING_HOME` in its
systemd unit or LaunchAgent, so the service uses the state home the installer
chose.


## Configuration: the `sparkwing` CLI and local runs

| Variable | Described in |
|---|---|
| `SPARKWING_CONFIG` | [ci-embedded](ci-embedded.md), [local-execution](local-execution.md), [machine-config](machine-config.md), [profiles](cli-profiles.md) |
| `SPARKWING_HOME` | [architecture](architecture.md), [caching](caching.md), [schedules](schedules.md), [deployment-modes](deployment-modes.md), [diagnosing-admission](diagnosing-admission.md), [local-execution](local-execution.md), [machine-config](machine-config.md), [native-mode](native-mode.md), [sdk](sdk.md), [security](security.md), [versioning](versioning.md), [cli-cache](cli-cache.md), [runners](cli-runners.md), [profiles](cli-profiles.md), [cli-doctor](cli-doctor.md), [cli-queue](cli-queue.md), [cli-runs](cli-runs.md), [cli-secrets](cli-secrets.md), [dashboard](cli-dashboard.md), [cli-version](cli-version.md) |
| `SPARKWING_AGENT` | [cli](cli.md#agent-started-runs) |
| `SPARKWING_BOUNDED_SCHEDULING` | Set to `1` before starting the controller to enable bounded scheduling on eligible PostgreSQL job transitions. By default the controller validates the full scheduling graph. |
| `SPARKWING_COMPACT_EXCHANGE` | Set to `1` before starting all hosted controllers to let eligible PostgreSQL jobs exchange compact documents. By default the controller sends full exchange replies and skips storing compact projections. |
| `SPARKWING_ENGINE_FULL_VERIFY` | [engine-policy](engine-policy.md#engine-reuse-within-a-process), [shared-runners](shared-runners.md#what-the-runners-os-user-exposes) |
| `SPARKWING_GATE_HOOK` | Set by a managed Git hook for the runs it starts; the CLI reads and removes it at startup. It is hook context, not a setting. See [hooks](hooks.md#hook-admission-class). |
| `SPARKWING_HOSTED_SLICE_SECONDS` | Select the prepaid slice for metered Cloud jobs on hosted PostgreSQL controllers. See [billing](billing.md#metering). |
| `SPARKWING_LOG_FORMAT` | [hooks](hooks.md), [cli-run](cli-run.md) |
| `SPARKWING_SECRETS_KEY` | [git-credentials](git-credentials.md), [machine-config](machine-config.md), [security](security.md), [cli-secrets](cli-secrets.md) |
| `SPARKWING_SECRETS_KEY_FILE` | [machine-config](machine-config.md), [cli-secrets](cli-secrets.md) |
| `SPARKWING_SECRETS_PREVIOUS_KEY` | [machine-config](machine-config.md), [security](security.md), [cli-secrets](cli-secrets.md) |
| `SPARKWING_TOOLCHAIN` | [versioning](versioning.md) |

## Configuration: release tooling

| Variable | Described in |
|---|---|
| `SPARKWING_RELEASE_SIGNING_KEY` | [security](security.md) |

## Controller administration

`sparkwing-controller admin` takes no store flags. It reads the deployment
record the serving controller writes to `$SPARKWING_HOME/deployment.json`, so
it must run with the controller's `SPARKWING_HOME`, which `kubectl exec` into
the controller pod provides. See [auth](auth.md#break-glass).

## Runtime

The job protocol supplies runtime identity. These names also have consumers in
Sparkwing code. See [node protocol](node-protocol.md).

| Variable | Described in |
|---|---|
| `SPARKWING_JOB_ID` | [node protocol](node-protocol.md) |
| `SPARKWING_RUN_ID` | [architecture](architecture.md) |
| `SPARKWING_GATE_INDEX` | [hooks](hooks.md) |
| `SPARKWING_GATE_PUSH_REFS` | [hooks](hooks.md#reading-what-is-being-pushed) |
| `SPARKWING_DEVELOPMENT_BUILD` | [versioning](versioning.md) |

## Test

| Variable | Why it stays |
|---|---|
| `SPARKWING_REQUIRE_PG` | Set to `1` when verifying PostgreSQL. A repository test that would skip because `SPARKWING_TEST_PG_URL` is unset or blank fails instead. |
| `SPARKWING_REQUIRE_TOOLS` | Set to `1` where every external tool the tests use is installed. A repository test that reports a missing tool or service through `pkg/testsupport/testenv` then fails instead of skipping. Some tests still skip on their own, including those in the SDK module. |
| `SPARKWING_TESTLEAK_HOST` | Marks the re-executed test binary in `internal/testleak`; it crosses exec, so it cannot be a flag. |
| `SPARKWING_TEST_MANAGER_GUARD_DIR` | Shares the deny guard and its invocation record with re-executed test children. It is an internal test marker, not permission to use a manager. |
| `SPARKWING_TEST_PG_URL` | Points the store test suite at a PostgreSQL database. |
| `SPARKWING_TEST_SHELL_BASH` | Names the Git Bash that runs a Windows test's fake `#!/bin/sh` tool; it crosses exec into the stand-in executable, so it cannot be a flag. |
| `SPARKWING_TEST_SHELL_EXE` | Marks the test binary `internal/testshell` re-executes as a Windows test's fake tool; it crosses exec, so it cannot be a flag. |
| `SPARKWING_TEST_USER_MANAGER` | Set to `1` only in the dedicated quiet native user-manager qualification tier to run real systemd or launchd tests. Ordinary runs use fakes or the unmanaged fixture backend and skip native cases visibly. |
| `SPARKWING_TEST_STORE` | Selects the store backend the store test suite runs against. |

## Other tools

| Variable | Defined by |
|---|---|
| `AWS_ENDPOINT_URL` | AWS SDK; see [deployment-modes](deployment-modes.md) |
| `AWS_ENDPOINT_URL_S3` | AWS SDK; see [deployment-modes](deployment-modes.md) |
| `GITHUB_REPOSITORY` | GitHub Actions |
| `INVOCATION_ID` | systemd; on Linux, a daemon started from a service or timer uses a separate user scope so it survives the invoking unit's exit |
| `KUBERNETES_SERVICE_HOST` | Kubernetes, in every pod; a runner reports it to the controller, see [runner bundle](../charts/sparkwing-runner-bundle/README.md) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | OpenTelemetry; see [observability](observability.md) |
| `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` | OpenTelemetry |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | OpenTelemetry |
| `OTEL_SERVICE_NAME` | OpenTelemetry |
| `OTEL_TRACES_SAMPLER_ARG` | OpenTelemetry |
| `GIT_CONFIG_COUNT` | git |
| `GIT_INDEX_FILE` | git |
| `GIT_SSH` | git |
| `GIT_SSH_COMMAND` | git |
| `SSH_AUTH_SOCK` | OpenSSH agent |
| `SUDO_UID` | sudo; `runners install-service` refuses to reuse the invoking account, see [shared runners](shared-runners.md) |
| `SUDO_USER` | sudo; read with `SUDO_UID` |
| `GOBIN` | Go toolchain |
| `GOMODCACHE` | Go toolchain |
| `GOPATH` | Go toolchain |
| `GOPRIVATE` | Go toolchain |
| `GOPROXY` | Go toolchain |
| `npm_config_registry` | npm; a runner's dependency proxy setting, which a node process receives |
| `GOWORK` | Go toolchain |
| `PATH` | the operating system |
| `SHELL` | the operating system |
| `LOCALAPPDATA` | Windows |
| `XDG_CACHE_HOME` | XDG Base Directory specification |
| `XDG_CONFIG_HOME` | XDG Base Directory specification |
| `XDG_RUNTIME_DIR` | XDG Base Directory specification |
| `XDG_DATA_HOME` | XDG Base Directory specification; the test sandbox in `internal/testleak` finds mise's data dir through it |
| `XPC_SERVICE_NAME` | launchd; on macOS, a local runner that launchd started compares it with its own label and removes its launchd entry as it exits |
| `ASDF_CONFIG_FILE` | asdf; the test sandbox in `internal/testleak` pins it so shims keep working after it moves HOME |
| `ASDF_DATA_DIR` | asdf; pinned by the test sandbox the same way |
| `ASDF_DEFAULT_TOOL_VERSIONS_FILENAME` | asdf; the test sandbox reads it to find the tool versions it pins as `ASDF_<TOOL>_VERSION` |
| `CI` | CI providers |
| `CLAUDECODE` | Claude Code; marks an agent-started run, see [cli](cli.md#agent-started-runs) |
| `CODEX_THREAD_ID` | Codex CLI; marks an agent-started run |
| `GEMINI_CLI` | Gemini CLI; marks an agent-started run |
| `CLICOLOR_FORCE` | terminal convention |
| `NO_COLOR` | terminal convention |

## Process environment policy

The registry owns these classifications. A trailing `*` denotes a name family.
Credential and removed-transport rows describe exclusions, not configuration.
Process-specific delivery rules come from `procenv.Build`: local pipeline
processes use captured values, remote pipelines use the configured allow list,
and Git receives the credential-free base plus proxy and CA settings.

Go toolchain settings (`GOPROXY`, `GOFLAGS`, `GOPATH`, `GOPRIVATE`,
`GONOPROXY`, `GONOSUMDB`, `GOSUMDB`, `GOTOOLCHAIN`, `GOINSECURE`) reach pipeline
processes on the requester's own machine: from the captured environment for a
local run, and from the hosting process's environment when the controller
authenticates the claimant as the requester's own host or a personal machine
the requester enrolled. Credentials embedded in a
`GOPROXY` entry or the `GOSUMDB` URL are registered with the masker before any
process starts, so logs show `***` in their place. A `GOPROXY` entry or
`GOSUMDB` URL with a path or query is masked whole, because proxies may carry an
access token there. Cloud and shared runners drop
these settings unless the operator's allow list names them.

When a CLI submission explicitly lists a reserved name in
`run.submit_env_allow`, it warns on stderr with the name and repair, even if
that variable is unset. Wildcard patterns still filter silently. Controller
and runner refusals also name the variable; none of these diagnostics print
its value. For tool settings such as `APPDATA` or `PSModulePath`, set the
variable in the pipeline's job environment instead, or ask the runner operator
to set it on the runner host and include its name in the operator's
`run.submit_env_allow`. Adding it to the requester's allow-list cannot override
this restriction. Engine-controlled names remain engine-controlled, and
credential-shaped names must use declared pipeline secrets.

A run can submit only its own names through `run.submit_env_allow`. Intake
refuses, and the CLI does not capture, any name the registry above owns other
than `AWS_REGION`, `AWS_DEFAULT_REGION`, `NO_COLOR`, `CLICOLOR_FORCE` and
`TERM`, any `SPARKWING_*` or Go toolchain name (`GOAUTH`, `GOCACHEPROG`, and
similar), and any name that loads code into a job or tool, in any case:
`LD_*`, `DYLD_*`, `GIT_*`, `SSH_*`, `CGO_*`, `NODE_*`, npm, yarn, pip and other
package-manager settings, `BASH_ENV`, `ENV`, `PYTHONPATH`, `PSModulePath`, `JAVA_TOOL_OPTIONS`,
and similar. Submitted names reach a shared runner only when its operator also
lists them, never replace a value the host sets itself, and never reach the
pipeline compile. Remote builds on a host the
run's owner does not own set `GOENV=off`, so a `go env -w` file on that host
does not change the build. A runner's own `CGO_ENABLED` does reach the pipeline
compile, which otherwise runs with `CGO_ENABLED=0`; see
[the key](caching.md#the-key).

| Variable | Class | Policy |
|---|---|---|
| `SPARKWING_RUNNER_NAME` | RuntimeClass | Composed from the sealed run and granted runner identity. |
| `SPARKWING_RUNNER_TYPE` | RuntimeClass | Composed from the sealed run and granted runner identity. |
| `SPARKWING_RUNNER_LABELS` | RuntimeClass | Composed from the sealed run and granted runner identity. |
| `SPARKWING_DRY_RUN` | RuntimeClass | Set to 1 only for a sealed dry run; absent on normal runs. Boolean readers accept only true values (1, t, T, TRUE, true, True); empty or invalid values mean false. |
| `SPARKWING_BRANCH` | RuntimeClass | Composed from the sealed run and granted runner identity. |
| `SPARKWING_COMMIT` | RuntimeClass | Composed from the sealed run and granted runner identity. |
| `SPARKWING_REPO` | RuntimeClass | Composed from the sealed run and granted runner identity. |
| `SPARKWING_TRIGGER_SOURCE` | RuntimeClass | Composed from the sealed run and granted runner identity. |
| `SPARKWING_ENGINE_VERSION` | RuntimeClass | Version of the engine executing the job. |
| `SPARKWING_TOOLCHAIN_ACTIVE` | Protocol | CLI or test marker; no pipeline inheritance. |
| `SPARKWING_TEST_*` | Protocol | CLI or test marker; no pipeline inheritance. |
| `HOME` | Tool | Minimal process base. |
| `USERPROFILE` | Tool | Windows home directory for native tools. |
| `APPDATA` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `HOMEDRIVE` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `HOMEPATH` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `XDG_DATA_HOME` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `PSModulePath` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `TMPDIR` | Tool | Minimal process base. |
| `LANG` | Tool | Minimal process base. |
| `LC_*` | Tool | Minimal process base. |
| `TZ` | Tool | Minimal process base. |
| `USER` | Tool | Minimal process base. |
| `SystemRoot` | Tool | Minimal process base. |
| `ComSpec` | Tool | Minimal process base. |
| `PATHEXT` | Tool | Minimal process base. |
| `TEMP` | Tool | Minimal process base. |
| `TMP` | Tool | Minimal process base. |
| `HTTP_PROXY` | Tool | Remote network and CA base; mask embedded credentials. |
| `HTTPS_PROXY` | Tool | Remote network and CA base; mask embedded credentials. |
| `NO_PROXY` | Tool | Remote network and CA base; mask embedded credentials. |
| `http_proxy` | Tool | Remote network and CA base; mask embedded credentials. |
| `https_proxy` | Tool | Remote network and CA base; mask embedded credentials. |
| `no_proxy` | Tool | Remote network and CA base; mask embedded credentials. |
| `NODE_EXTRA_CA_CERTS` | Tool | Remote network and CA base; mask embedded credentials. |
| `SSL_CERT_FILE` | Tool | Remote network and CA base; mask embedded credentials. |
| `GIT_SSL_CAINFO` | Tool | Git CA bundle path; inherited by source acquisition. |
| `GIT_SSL_CAPATH` | Tool | Git CA directory; inherited by source acquisition. |
| `NODE_OPTIONS` | Tool | Job assignment is always startup environment. |
| `GODEBUG` | Tool | Job assignment is always startup environment. |
| `GOMAXPROCS` | Tool | Job assignment is always startup environment. |
| `TERM` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `TERM_PROGRAM` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `MSYSTEM` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `GOCACHE` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `GOPROXY` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `GOFLAGS` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `GOPATH` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `GOPRIVATE` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `GONOPROXY` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `GONOSUMDB` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `GOSUMDB` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `GOTOOLCHAIN` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `GOINSECURE` | Tool | Go toolchain; inherited on the requester's own machine with embedded credentials masked, dropped by Cloud and shared runners unless allow-listed. |
| `npm_config_cache` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `PIP_INDEX_URL` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `PIP_TRUSTED_HOST` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `KUBECONFIG` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `OTEL_*` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `AWS_PROFILE` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `AWS_REGION` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `AWS_DEFAULT_REGION` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `DOCKER_HOST` | Tool | Tool-owned; remote pipeline delivery requires operator allow-list unless minimal or network base. |
| `AWS_ACCESS_KEY_ID` | Credential | External credential; never emitted by Build. |
| `AWS_SECRET_ACCESS_KEY` | Credential | External credential; never emitted by Build. |
| `AWS_SESSION_TOKEN` | Credential | External credential; never emitted by Build. |
| `GITHUB_TOKEN` | Credential | External credential; never emitted by Build. |
| `GH_TOKEN` | Credential | External credential; never emitted by Build. |
| `ACTIONS_ID_TOKEN_REQUEST_TOKEN` | Credential | External credential; never emitted by Build. |
| `ACTIONS_ID_TOKEN_REQUEST_URL` | Credential | External credential; never emitted by Build. |
| `SPARKWING_NODE_TOKEN` | Credential | Removed transport; forbidden in all Build output. |
| `SPARKWING_AGENT_TOKEN` | Credential | Removed transport; forbidden in all Build output. |
| `SPARKWING_CACHE_GRANT` | Credential | Removed transport; forbidden in all Build output. |
| `SPARKWING_SOURCE_TOKEN` | Credential | Removed transport; forbidden in all Build output. |
| `SPARKWING_API_TOKEN` | Credential | Removed transport; forbidden in all Build output. |
| `SPARKWING_LEASE_TOKEN` | Credential | Removed transport; forbidden in all Build output. |
| `SPARKWING_NODE_URL` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_PROTOCOL_HANDLES` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_NODE_CLAIM_*` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_CONTROLLER_URL` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_NODE_ID` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_WINGD_BIN` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_SOURCE_DIR` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_STATE_DB` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_STANDALONE_REASON` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_DEBUG_PAUSE_*` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_ADMISSION_CLASS` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_WORKERS` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_REPO_*` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_GITCACHE_URL` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_CACHE_URL` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_PG_URL` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_RERUN` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_RERUN_REFS_DIR` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_CONFIG_ENV` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_FLEET_CONFIG` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_PROFILES` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_REPOS` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_SECRETS` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_START_AT` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_STOP_AT` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_ONLY` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_NO_CACHE` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_REF` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_ALLOW` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_MODE` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_FLEET_PARENT_*` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_SOURCE_BUNDLE_OBJECT` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `SPARKWING_WORKTREE_BASE_*` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
| `_SPARKWING_*` | Protocol | Removed engine transport or option; never read as configuration or inherited. |
