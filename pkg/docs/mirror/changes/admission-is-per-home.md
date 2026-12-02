### Docs

- **docs:** State that admission and concurrency groups are enforced per home
  The admission policy and the `ScopeBox` and `Scope` documentation now say
  that each Sparkwing home runs its own controller with its own CPU and memory
  ledger and concurrency groups. Two homes on one machine do not coordinate: a
  box group bounds only its own home's jobs, a global group such as a land
  queue admits one holder in each home, and each controller counts the other's
  running work as external load.
