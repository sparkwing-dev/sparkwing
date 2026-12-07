## Upgrade the store in place to schema baseline 55

Schema 55 adds a partial index for unfinished jobs by run. The controller
builds the index during startup. PostgreSQL blocks writes to the jobs table
during the build. SQLite takes its normal pre-upgrade backup.

The controller uses the index to check whether a report can leave the run open
without scheduling another job. The last completion still checks the full graph
before settling the run. Set `SPARKWING_FULL_SCHEDULING_VALIDATION=1` and restart
the controller to use the full check for all job reports.
