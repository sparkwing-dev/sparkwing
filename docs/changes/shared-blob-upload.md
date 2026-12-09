### Fixed

- **Storage:** Empty job outputs hold the SQLite connection for less time
  Upload reservations check matching records in the job's repository before
  loading their source and job data. A digest shared by many records in that
  repository or by many manifests in the team can still take longer to check.
