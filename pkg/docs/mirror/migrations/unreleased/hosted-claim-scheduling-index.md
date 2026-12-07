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
