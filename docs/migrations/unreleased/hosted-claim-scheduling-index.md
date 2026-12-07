## Upgrade the store in place to schema baseline 54

Schema 54 adds two partial indexes for unfinished jobs and for jobs awaiting
release or cancellation. The controller builds them while upgrading from
schema 53 at startup. PostgreSQL blocks writes to the jobs table during the
build. SQLite takes its normal pre-upgrade backup.

The bounded read applies only while no other job in the run is awaiting release
or cancellation and the run meets the fast path's eligibility conditions. The
last completion still validates the full graph. Set
`SPARKWING_FULL_SCHEDULING_VALIDATION=1` and restart the controller to use full
graph validation on awards, starts, and reports.

Schema 54 also adds three columns for job-scoped hosted exchange. Newly accepted
eligible plans store a projection and each job's proof beside the existing flat
plan seal. Pods keep the accepted masking identifiers and check collisions
locally. Legacy runners and runs with no eligible projection use the full reply.

Finish upgrading every hosted controller replica before launching Pods that opt
into compact exchange. If an older replica serves a startup snapshot without the
root, the Pod returns a retryable unavailable error.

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

New hosted Pods opt into compact exchange whenever startup omission is enabled.
Start the controller with `--node-snapshot-omission=false` to disable compact
exchange and send full accepted documents.
