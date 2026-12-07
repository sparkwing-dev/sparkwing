## Upgrade the store in place to schema baseline 54

Schema 54 adds two partial indexes for unfinished jobs and for jobs awaiting
release or cancellation. The controller builds them while upgrading from
schema 53 at startup. PostgreSQL blocks writes to the jobs table during the
build. SQLite takes its normal pre-upgrade backup.

Full scheduling validation remains the default. Set
`SPARKWING_BOUNDED_SCHEDULING=1` before controller startup to enable bounded
reads on eligible PostgreSQL transitions while no other job is awaiting
release or cancellation. The last completion still validates the full graph.

Schema 54 also adds three columns for job-scoped hosted exchange. Compact
exchange is off by default. Set `SPARKWING_COMPACT_EXCHANGE=1` before
starting every hosted controller replica to enable it independently of bounded
scheduling. With that switch set, startup omission enabled, and Pod opt-in,
newly accepted eligible plans carry a compact projection and a job proof.
Pods keep the accepted masking identifiers and check collisions locally.
Plans accepted while the switch is off have no compact projection and continue
to use the full reply after it is enabled.

If a replica cannot verify a compact award's proof root at startup, the Pod
returns a retryable unavailable error. Finish upgrading every replica before
enabling compact exchange.

### Integrity checks

A bounded scheduling request compares each job declaration it touches with the
hash stored on that job's row. Editing both fields together can pass that
check. An added or missing job elsewhere in the run can also go undetected on
that request. The controller trusts the stored claim projection's
`award_can_skip_idle_graph` flag when choosing the bounded path. Full checks
catch persistent drift when they run.

The compact bootstrap source and engine come from a separate stored projection.
Full scheduling validation does not verify that projection against acceptance.
The Pod compares the bootstrap fields with the exchange award.

A compact Pod verifies its job and shared settings against the stored compact
root. Between acceptance and the next full check, a coordinated change to the
projection, root and proof can pass that verification. Full scheduling checks
and terminal settlement recompute the root from the accepted plan and check it
against the stored projection.

The expansion writer validates the job rows it intends to insert, so a fault
that changes a row during insertion is caught by the first persisted scheduling
read before the changed child can be awarded.

Start the controller with `--node-snapshot-omission=false` to disable
startup omission and compact exchange even when the compact switch is set.
