<!-- GENERATED from the CLI command registry by `sparkwing commands --format markdown --output plain`. Do not edit by hand; regenerate with `bash bin/gen-cli-docs.sh`. -->
<!-- markdownlint-disable MD004 MD007 MD030 MD032 -->
# CLI reference: sparkwing operator

Every `sparkwing operator` command, flag, and argument, generated from the CLI's own command registry. All command groups are indexed in [cli-reference.md](cli-reference.md).

## `sparkwing operator`

Manage deployment operations

### Subcommands

- `teams` -- Create teams and renew their administrators under operator authority
- `warm-capacity` -- Manage warm Cloud capacity per hardware class
- `limits` -- Manage deployment operational ceilings
- `object-store` -- Manage storage settings and object-store request budgets
- `secrets` -- Maintain the controller's sealed values
- `tokens` -- Manage deployment service credentials

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing operator limits`

Manage deployment operational ceilings

### Subcommands

- `set` -- Set a deployment operational ceiling
- `show` -- Print every compute guard and visible runner usage

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing operator limits set`

Set a deployment operational ceiling

Change an operational limit or signup setting under operator authority. Values above deployment ceilings are refused.

Operational ceilings and signup settings only; values above ceilings are refused, never silently clamped.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--setting GUARD` | Name of the operational guard to change, as operator limits show lists it. (required) |
| `--value N` | New value for the guard as a nonnegative integer; a value above the deployment's ceiling is refused, not clamped. (required) |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator limits show`

Print every compute guard and visible runner usage

Show operational limits and visible runner usage under operator authority.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator object-store`

Manage storage settings and object-store request budgets

### Subcommands

- `reset-breaker` -- Clear a tripped object-store budget or ceiling freeze
- `show-settings` -- Show the controller's storage settings
- `set-retention` -- Set run and node metric retention
- `status` -- Show the controller's object-store request budget

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing operator object-store reset-breaker`

Clear a tripped object-store budget or ceiling freeze

Clear the controller's tripped object-store budget breaker under operator authority.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator object-store set-retention`

Set run and node metric retention

Update the supplied retention windows. Other storage settings keep their values.

Set either retention window or both. Zero disables expiration for that window. Each retention worker reads the new value on its next pass without a restart.

Use the local controller as its OS owner, or select a deployment administrator profile.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |
| `--run-retention-days DAYS` | Keep finished runs for this many days. Zero disables run expiration. |
| `--node-metric-retention-days DAYS` | Keep node metrics for this many days. Zero disables node metric expiration. |

### Examples

```sh
# Keep finished runs for 30 days
sparkwing operator object-store set-retention --run-retention-days 30
```

## `sparkwing operator object-store show-settings`

Show the controller's storage settings

Show retention windows, the database alarm threshold and the default storage tier.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator object-store status`

Show the controller's object-store request budget

Show the controller's object-store request budget and breaker state.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator secrets`

Maintain the controller's sealed values

### Subcommands

- `rotate` -- Reseal every stored secret and key under the current key

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing operator secrets rotate`

Reseal every stored secret and key under the current key

Reseal the controller's stored secrets and keys under its current encryption key. Use --verify to check remaining old-key rows without writing.

Reseal every team's secrets, git credentials, run arguments and submitted run environments, and the session signing key, under the controller's current key. Run arguments stored before argument sealing are sealed for the first time. Run it after the previous key is mounted beside the new one; remove the previous key only when nothing is reported unreadable.

Repeats safely. JSON retains the counts, previous_key_only, plaintext_run_arguments and each unreadable row's purpose, team and name; values never appear.

--verify writes nothing and counts the rows that still open only under the previous key and the run documents still holding plaintext arguments; retire the previous key when previous_key_only is zero and nothing is unreadable.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--verify` | Change nothing and count the rows that still open only under the previous key; retire that key once this reports zero and nothing unreadable. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator teams`

Create teams and renew their administrators under operator authority

### Subcommands

- `show` -- Show a team and its protected node label
- `create` -- Create a team and issue its first administrator credential
- `reissue-admin` -- Issue a fresh administrator credential for a team nobody signs in to

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing operator teams create`

Create a team and issue its first administrator credential

Create a team and print its first administrator credential once. Existing or retired slugs are refused.

Create a new team and its first team-admin credential atomically under operator authority. Existing or retired team slugs are refused.

JSON includes the one-time capability and account metadata. Plain and pretty print the capability once. This operation is never retried automatically.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--team SLUG` | Slug for the new team; a slug that exists or was retired is refused. (required) |
| `--display-name NAME` | Human-readable name for the new team, the slug by default. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator teams reissue-admin`

Issue a fresh administrator credential for a team nobody signs in to

Print a fresh administrator credential once for a team nobody signs in to. Teams with members who sign in or open invitations are refused.

Issue a new team-admin credential for an existing team under operator authority. It serves a team nobody signs in to, such as a monitoring team made with operator teams create, whose only administrator is a credential with a fixed 30-day lifetime. The new credential has the same owner grants and the same 30-day lifetime.

The team must have no member with an email or a sign-in identity and no open invitation, and the account it was created with must still own it; otherwise the request is refused with conflict and nothing changes. A team that people sign in to renews credentials through its own owners. A team whose people have all left becomes eligible again while that account still owns it.

For routine renewal, omit --revoke-previous: mint and deploy replacement tokens from the new credential, then revoke each old administrator prefix with tokens revoke. --revoke-previous is the compromise response: in the same transaction it revokes every earlier administrator credential, including earlier reissues, and every token and session derived from them, so deployed tokens stop at once. Invitations, runner bindings, triggers and secrets made with an old credential survive it.

JSON includes the one-time capability, its expiry and the revoked capability prefixes. Plain and pretty print the capability once. This operation is never retried automatically.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--team SLUG` | Slug of an existing team that nobody signs in to. (required) |
| `--revoke-previous` | Compromise response: also revoke every earlier administrator credential of the team, including earlier reissues, and every token and session derived from them, at once. Omit it for routine renewal. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator teams show`

Show a team and its protected node label

Show a team and the protected node label used for its Cloud capacity.

Show the team's protected node label and value when binding shared Cloud capacity.

The value is derived from the deployment's Cloud Job namespace and the team, so two deployments on one cluster never share a team's nodes.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--team SLUG` | Slug of the team to show. (required) |
| `--job-namespace NAMESPACE` | Kubernetes namespace this deployment runs Cloud Jobs in; the team's node label value is derived from it and the team. (required) |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator tokens`

Manage deployment service credentials

### Subcommands

- `create` -- Issue a deployment service credential
- `list` -- List deployment service credentials
- `revoke` -- Revoke a deployment service credential
- `rotate` -- Rotate a deployment service credential

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing operator tokens create`

Issue a deployment service credential

Issue a deployment service credential and print its bearer once.

Only deployment service credentials; never console trust, grants, freezes or account deletion powers. Licensed self-hosters have no deployment-admin token path.

Use the deployment /operator/tokens routes. JSON includes the new bearer and metadata; plain emits the bearer once. TTL accepts nonnegative whole seconds, including zero for no expiry.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--type KIND` | Kind of credential to issue, service by default; deployment is refused by this command. Values: service, deployment. |
| `--principal NAME` | Name of the service the credential is issued to; the controller requires it. |
| `--scope SCOPE` | Credential scope. Repeatable; comma-separated values are accepted. |
| `--ttl DURATION` | Lifetime of the new credential in whole seconds or a duration; omitted or zero issues a credential that never expires. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator tokens list`

List deployment service credentials

List deployment service credential metadata without revealing bearers.

Read deployment credential metadata. JSON emits one record per token, with exact scopes and no bearer. Plain emits prefixes. --token selects one prefix.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--token PREFIX` | Token identifier or prefix. |
| `--type KIND` | List only credentials of this kind. Values: service, deployment. |
| `--include-revoked` | Also list credentials that have been revoked. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator tokens revoke`

Revoke a deployment service credential

Revoke the deployment service credential selected by its prefix.

Revoke through the deployment token route. JSON retains the confirmed revocation; plain emits the prefix.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--token PREFIX` | Token identifier or prefix. (required) |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator tokens rotate`

Rotate a deployment service credential

Replace a deployment service credential and print its new bearer once.

Rotate through the deployment token route. JSON includes the new bearer, metadata and old revocation time; plain emits the new bearer. Grace defaults to 24h. Zero TTL preserves the old remaining lifetime. Durations use nonnegative whole seconds.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--token PREFIX` | Token identifier or prefix. (required) |
| `--grace DURATION` | How long the old credential keeps working after rotation, in whole seconds or a duration, 24h by default; zero revokes it at once. |
| `--ttl DURATION` | Lifetime of the replacement credential in whole seconds or a duration; omitted or zero keeps the old credential's remaining lifetime. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator warm-capacity`

Manage warm Cloud capacity per hardware class

### Subcommands

- `show` -- Show warm capacity policies and start-time metrics
- `set` -- Set Off, Manual or Auto warm capacity for one class

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing operator warm-capacity set`

Set Off, Manual or Auto warm capacity for one class

Set the warm Cloud capacity policy for one hardware class.

Replace one class policy. Off is the default. Counts default to zero and the start-time target to 20s.

Auto uses the higher of cold-start waits / 2 rounded up and current warm + 1 when the hourly median exceeds the target, clamped to min/max.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--class CLASS` | Cloud hardware class, such as sparkwing-2cpu. (required) |
| `--mode MODE` | off, manual or auto. (required) |
| `--count N` | Warm nodes to hold in manual mode, zero by default. |
| `--min N` | Minimum warm nodes in auto mode, zero by default. |
| `--max N` | Maximum warm nodes in auto mode, zero by default. |
| `--start-time-target DURATION` | Positive job start-time target as a duration, 20s by default. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing operator warm-capacity show`

Show warm capacity policies and start-time metrics

Show warm Cloud capacity policies and job start-time metrics.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |
