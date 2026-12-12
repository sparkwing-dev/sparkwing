### Fixed

- **runner:** Let a local run resume from a child wait when another run holds the owner slot
  This resolves a deadlock when the other run needs a concurrency group held
  by the parent. The resumed owner counts against new owner claims and reported
  slot usage.
