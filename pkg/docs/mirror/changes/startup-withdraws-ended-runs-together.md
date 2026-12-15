### Fixed

- **admission:** Withdraw queued work together when several runs end
  Releasing one run's lease could briefly grant capacity to another finished
  run. At startup and during periodic cleanup, the local daemon now removes
  all queued requests for the runs it identifies as finished before releasing
  their leases. Startup also handles runs deleted by storage retention,
  including on the first start after upgrading, which no longer records a
  run order for an ended run or grants it capacity.
