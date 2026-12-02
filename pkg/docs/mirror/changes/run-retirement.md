### Changed

- **store (Breaking):** The runs-store schema baseline advances to version 52 to retire runs without scanning history
  The schema adds `run_retirements`, a durable mark for each run retention has chosen to delete, `run_pins`, and
  partial indexes that let deleting a run find its rows by run instead of walking the team's history. Existing
  stores upgrade in place and keep their run history. Older binaries refuse the upgraded store. See the
  [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-52).
- **controller:** Run retention deletes a run together with its logs, in short paced steps, with no hourly cap
  A run past `run_retention_days` no longer waits for its log objects to expire first: retention deletes them, then
  the run. Each step deletes at most 100 jobs, 2,000 events or 100 log objects of one run, and runs and teams take
  turns, so other writers wait milliseconds behind it. A restarted controller finishes the runs an earlier one
  marked. Marking a run is final: from then on it cannot be retried, pinned or written to, and reads show it as
  being deleted. At most 200 runs are marked at once, so retention stops marking while deletes keep failing.
- **controller:** Run retention keeps what a person or live work still needs
  Whatever its age, retention keeps the last finished run and the latest successful run of each pipeline and branch
  (runs with no branch form their own group), a pinned run, a run with claimed work or uploads in progress, and any
  run a live run retries or replays, at any depth, or a finished child of a live parent.
- **controller (Breaking):** Age retention now deletes runs that finished normally, starting with the whole backlog
  On earlier releases every finished run queued internal effects that nothing delivered, and retention skipped any
  run with an undelivered effect, so `run_retention_days`, including the 90-day default of multi-team controllers,
  never deleted a normally finished run. Undelivered effects and webhook deliveries no longer hold a run. Webhook
  deliveries expire within a day of the finish. A GitHub check or profile update is retried until delivered, so one
  still undelivered when its run reaches the age limit is dropped with the run: after an outage longer than the
  retention age, the GitHub check stays at its last delivered state. The first pass after this upgrade
  deletes every eligible run past the limit; this cannot be undone. It is paced like any other pass, and the
  controller log reports each pass's count and the oldest and newest run it deleted. See the
  [migration guide](docs/migrations/_unreleased.md#the-first-retention-pass-deletes-the-backlog-past-the-limit).

### Added

- **cli:** `sparkwing runs pin` and `sparkwing runs unpin` keep a run from retention until it is unpinned
  A pinned run stays whatever its age, and deleting it is refused until it is unpinned; its logs and outputs still
  expire on their own schedule. The run's creator or a team admin may pin or unpin it, through `PUT` and
  `DELETE /api/v1/runs/{run}/pin`.
