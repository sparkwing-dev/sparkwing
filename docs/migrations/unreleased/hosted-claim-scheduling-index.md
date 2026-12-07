## Upgrade the store in place to schema baseline 54

Schema 54 adds a partial index for unreleased and cancelled jobs. The controller
builds the index while upgrading the store at startup. PostgreSQL takes a lock
that blocks writes to the jobs table during the build. SQLite creates its normal
pre-upgrade backup before building the index.

Newly accepted plans store the source fields used by the hosted launcher. Older
plans and launchers continue to use the full claim response. On PostgreSQL, set
`SPARKWING_FULL_SCHEDULING_VALIDATION=1` in the controller environment and
restart it to check the full scheduling graph on every job award and start.
