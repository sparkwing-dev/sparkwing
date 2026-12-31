## Open a home from before v0.99.0 with v0.99.0 first

The local controller saves its queue in the home. It no longer converts a queue
that a release before v0.99.0 saved. A home that a v0.99.0 controller has
started on needs no change.

For an older home, before you install this release:

1. Install v0.99.0.
2. Run `sparkwing daemon start` once. That controller saves the queue in the
   current form.
3. Install this release.

Without these steps, work left in the saved queue has one of these results:

- The controller refuses to start with `has no stored rank`, or with
  `conflicts with stored rank 0` for a run of a remote controller. The queue was
  saved before runs had a saved rank.
- The controller refuses to start with `fits free capacity but is still queued`.
  The job waited only for a semaphore.
- The controller starts, and a job that waited for a semaphore and also for
  cores or memory later runs without the semaphore's limit.
