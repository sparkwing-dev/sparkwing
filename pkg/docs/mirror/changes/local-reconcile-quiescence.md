### Changed

- **Local controller:** Quiet SQLite controllers skip full reconciliation until work changes or a lease needs renewal. Quiet, ungrouped reservations renew about every 30 seconds and normally survive for 30 to 60 seconds after a crash when they have a one-minute lease. Grouped runs still renew every second. [Local reservation recovery](local-execution.md#local-controller-reservation-recovery)
