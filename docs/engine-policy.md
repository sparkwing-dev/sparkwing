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

## Engine reuse within a process

A host process hashes the whole engine executable the first time it uses it. On a single-user host it may then skip later hashes. After a hash that matches, the process remembers that file's identity in memory: its device and inode, size, modification time and change time. A later job attempt reads that identity from the opened file and skips the hash when every field is unchanged. This applies to official engines and to the retained engine of a local SDK replacement, keyed by path, version or pin, target and trusted keys. Signed SDK and engine policy is still evaluated on every attempt. Nothing about the shortcut is written to disk, so a new process hashes the engine again, and tampering the shortcut missed fails loudly then.

A matching identity is a shortcut that assumes every process able to write the engine belongs to the host's own user. It never proves the bytes are unchanged.

The shortcut applies only to `sparkwing` runs and the local controller's runner, and only on Linux ext2, ext3 or ext4. These three share one filesystem number, so the check cannot tell them apart. ext4 is the member tested with the real stamper, and ext2 and ext3 are admitted on that basis.

Everything else hashes the engine on every attempt:

- every runner enrolled with `sparkwing runners add`: personal, shared or `--service-user`. A runner process cannot prove whose jobs it runs, because only the controller knows a runner's role;
- hosted work Pods, which serve one claim each;
- tmpfs, because writes through a shared memory mapping never move its times;
- overlayfs, because it hides the filesystem beneath it;
- XFS, Btrfs, ZFS, network, FUSE and 9p mounts, including WSL drive mounts;
- macOS and Windows.

XFS, Btrfs, ZFS and APFS have not been checked yet, so they stay on the full hash. A file changed in the last two seconds, an identity that moved or an error reading it also causes a full hash. The two-second wait means a rewrite inside one timestamp tick cannot keep the recorded times.

The shortcut catches an ordinary rewrite, replacement by rename, truncation, and a rewrite that restores the modification time, because the change time moves and an unprivileged process cannot set it back. It does not catch a process running as the same OS user that changes the bytes without moving the change time. On ext4, a write through a shared memory mapping to a page that was already dirty when the identity was recorded moves neither time, even after `msync`; only a later write, once writeback has cleaned the page, moves them. Changing the system clock, which needs privilege, can do the same. Neither check covers bytes swapped between the check and a later open by path. On a single-user machine, same-user code already sits inside the [local trust boundary](security.md). On runners, job code from anyone the runner serves runs as the runner's user, which is why runners keep the hash; see [what the runner's OS user exposes](shared-runners.md#what-the-runners-os-user-exposes).

Set `SPARKWING_ENGINE_FULL_VERIFY=1` to hash on every attempt where the shortcut would apply. Any value other than empty, `0` or `false` does the same. The variable can only add verification: no value lets a runner or hosted Pod skip the hash. The local controller's runner inherits the environment the controller started with. To apply the variable to it, export the variable, run `sparkwing daemon stop`, then start the next run from that shell.

Upgrade verification reads the selected engine's command index to choose its
pipeline detail verb. Published engines can advertise `describe`, while newer
engines advertise `show`. The invoking CLI's spelling changes neither the SDK
pin nor the selected engine.

A corrupt cache entry fails with an integrity error. Remove the affected release directory named by the error and retry to fetch and verify it again.

## Publication

Each SDK publication decision retains `sdk-entry-go.json` or `sdk-entry-typescript.json` on the immutable engine release. Each file contains a JSON array of SDK entries. An unchanged source digest retains the prior entry verbatim. A changed digest requires a separately chosen SDK version and successful SDK publication before retaining the entry.

Authenticate the previous policy with `go run ./cmd/verify-release --index-out DIR --verify` before reading `DIR/versions.json`. Publication passes the retained arrays to `verify-release --sdk-entries FILE`. The signer preserves previous entries and refuses a changed protocol or digest for an existing language/version pair. Release artifacts cannot set revocations. Policy operators sign revocations through the policy itself.

`bin/publish-release-index.sh` downloads both SDK entry assets from the selected release tag and merges their arrays. Index-only retries consume those same assets. `--accepted-sdk-protocols 2` declares the required engine's accepted protocol set. Pass a comma-separated list when an engine implements multiple protocols. Historical engine records retain their original declarations. A publication adds only its required engine release. Other public releases wait for their own declared protocol sets.
