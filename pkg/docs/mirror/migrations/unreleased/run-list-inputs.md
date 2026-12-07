## Upgrade the store in place to schema baseline 55

Back up the store before upgrading from schema 54. Start one controller with the
new binary and allow it to finish before starting other replicas. The upgrade
reads each run's request and retry history once to store the fields displayed
by run lists. SQLite also builds a covering index. Allow space for the new data,
the transaction and, on SQLite, the automatic pre-upgrade backup. PostgreSQL
blocks concurrent access to the runs table while the upgrade transaction holds
its table lock.

To return to the older controller, stop the new version and restore the
pre-upgrade backup. Runs and updates recorded after that backup are lost.
