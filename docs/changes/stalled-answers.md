### Fixed

- **dashboard:** Pages keep refreshing after an answer stalls partway
  Queue, Capacity, Schedules and an open run stopped updating until you reloaded
  the page. They now try again after 10 seconds, or 30 for a run's detail.
  On a slow connection, a read that used to finish late now fails and is tried
  again.
