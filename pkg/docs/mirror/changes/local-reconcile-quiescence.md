### Changed

- **Local controller:** Quiet SQLite controllers skip full reconciliation until work changes or a lease needs renewal. Quiet reservations with a one-minute lease normally survive for 30 to 60 seconds after a crash. [Local reservation recovery](local-execution.md#local-controller-reservation-recovery)
