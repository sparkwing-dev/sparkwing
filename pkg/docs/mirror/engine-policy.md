# Signed SDK and engine policy

`versions.json` and its detached Ed25519 signature authorize engines and SDKs independently. The signed body retains engine records in `versions` and SDK entries in `sdks`.

```json
{
  "sdks": [
    {"language": "go", "version": "v0.1.0", "protocol": 2, "source_digest": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
    {"language": "typescript", "version": "v0.72.0", "protocol": 2, "source_digest": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
  ],
  "versions": [
    {"version": "v0.80.0", "published_at": "2026-11-09T00:00:00Z", "support_until": "2027-11-09T00:00:00Z", "accepted_sdk_protocols": [2]}
  ]
}
```

The example shows the mapping fields. The full policy also carries `format`, `published_at`, `latest`, `minimum`, and `revoked`. `latest`, `minimum`, and top-level `revoked` describe engine releases. An SDK entry's optional `revoked` object uses the same restriction fields: `version`, `reason`, `security`, `announced_at`, and `effective_at`. Its restriction applies only to that language and SDK version. Versions use canonical `v` prefixes in the policy, including TypeScript entries.

`pipeline upgrade` first selects the highest permitted SDK version for the repository's language. `--version` selects an explicit SDK version. It then selects the highest permitted engine declaring acceptance of the SDK's protocol. An engine release can leave every SDK entry unchanged. The accepted run retains the SDK pin and engine version separately. Resuming that run checks its recorded engine and SDK policy rather than selecting a newer engine. Engine binary updates continue to use engine release versions. Repository Go SDK updates and their previews select signed Go SDK entries too. Version reports expose `project.sdk_latest` separately from the engine's `latest_release`. Reporting and update previews verify policy without writing state.

Local execution reads the cached signed mapping without fetching policy. An unlisted SDK cannot select an engine. Run `sparkwing update` to refresh the policy cache. A verified engine binary alone does not authorize an SDK-to-engine mapping.

Each host process authenticates a cached engine's signatures, release layout, executable version and platform once per trusted key set. Reuse checks the unchanged verification record and the executable's bytes, as described in [Engine reuse within a process](#engine-reuse-within-a-process), before selecting or installing its SDK. Records kept in memory contain digests and identities, never executable bytes. A process restart repeats the signature checks.

### Engine reuse within a process

A run host, runner, local controller or hosted work Pod hashes the whole engine executable the first time it uses it. After a hash that matches, the process remembers that file's identity in memory: its device and inode, size, modification time and change time. A later job attempt reads that identity from the opened file and skips the hash when every field is unchanged. The process applies this to official engines and to the retained engine of a local SDK replacement, keyed by its path, version or pin, target and trusted keys. Signed SDK and engine policy is still evaluated on every attempt. Nothing about the shortcut is written to disk, so a new process hashes the engine again.

Any change to the identity, an error reading it, or a file changed in the last two seconds causes a full hash. The two-second wait means a rewrite inside one timestamp tick cannot keep the recorded times. Only filesystems whose kernel sets the change time qualify. On Linux these are ext2/3/4, XFS, Btrfs, tmpfs, overlayfs and ZFS. On macOS they are APFS and HFS+. Network, FUSE and 9p mounts, including WSL drive mounts, always hash. Windows always hashes, because any process with write-attribute access can set a file's change time there.

The shortcut still catches an ordinary rewrite, replacement by rename, truncation, and a rewrite that restores the modification time, because the change time moves and an unprivileged process cannot set it back. It does not catch a process running as the same OS user that changes the bytes without moving the change time. Writes through a shared memory mapping made before the check can do that: tmpfs never updates the times for these writes, and other filesystems update them only on the first write after writeback. Changing the system clock, which needs privilege, can do the same. Neither check covers bytes swapped between the check and a later open by path. This is a weaker guarantee than a hash on every attempt, accepted for speed. On a single-user machine, same-user code already sits inside the [local trust boundary](security.md). For shared runners, see [what the runner's OS user exposes](shared-runners.md#what-the-runners-os-user-exposes).

Set `SPARKWING_ENGINE_FULL_VERIFY=1` to hash the engine on every attempt, as releases before this change did. Any value other than empty, `0` or `false` turns it on. Set it in the environment of the process that runs jobs. For a runner service, that is the service's environment.

Upgrade verification reads the selected engine's command index to choose its
pipeline detail verb. Published engines can advertise `describe`, while newer
engines advertise `show`. The invoking CLI's spelling changes neither the SDK
pin nor the selected engine.

A corrupt cache entry fails with an integrity error. Remove the affected release directory named by the error and retry to fetch and verify it again.

## Publication

Each SDK publication decision retains `sdk-entry-go.json` or `sdk-entry-typescript.json` on the immutable engine release. Each file contains a JSON array of SDK entries. An unchanged source digest retains the prior entry verbatim. A changed digest requires a separately chosen SDK version and successful SDK publication before retaining the entry.

Authenticate the previous policy with `go run ./cmd/verify-release --index-out DIR --verify` before reading `DIR/versions.json`. Publication passes the retained arrays to `verify-release --sdk-entries FILE`. The signer preserves previous entries and refuses a changed protocol or digest for an existing language/version pair. Release artifacts cannot set revocations. Policy operators sign revocations through the policy itself.

`bin/publish-release-index.sh` downloads both SDK entry assets from the selected release tag and merges their arrays. Index-only retries consume those same assets. `--accepted-sdk-protocols 2` declares the required engine's accepted protocol set. Pass a comma-separated list when an engine implements multiple protocols. Historical engine records retain their original declarations. A publication adds only its required engine release. Other public releases wait for their own declared protocol sets.
