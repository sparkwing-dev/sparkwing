### Changed

- **controller + runner:** Cloud launcher activation sync supports a compact response projection via `X-Sparkwing-Launcher-Sync-Format: activation-v1`
  When a launcher opts in with a single `X-Sparkwing-Launcher-Sync-Format: activation-v1` header,
  the controller returns matched live Cloud work-node activation decisions in `activated_v1`
  without repeating full sealed specs and plans while keeping `awards`, `retired`, `deferred`,
  `prepared`, and legacy fallback unchanged.
