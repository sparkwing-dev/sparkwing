### Fixed

- **runner:** Cleanup waits for exiting processes when it lists them with `ps`
  Without the kernel's process listing, an exiting process looked like it had
  left the job, so cleanup could finish while files were still held. A line of
  `ps` output that cannot be read now fails the listing instead of being skipped.
