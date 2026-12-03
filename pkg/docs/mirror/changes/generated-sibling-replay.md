### Fixed

- **runner + controller:** v0.85.1 fixes jobs from a generator that emits two or more jobs on Sparkwing Cloud and registered runners
  From v0.68.0 through v0.85.0, every job created by a generator that emitted two or more jobs failed with
  `plan_drift`, "generator replay added a job absent from the accepted expansion", when it ran on Sparkwing Cloud or
  on a registered runner, including GitHub Actions runners. A local `sparkwing run` was unaffected. v0.85.1 fixes it:
  the job host now asks the controller which jobs the accepted expansion holds, instead of reading its sibling jobs,
  which its award does not allow. The fix needs both the controller and the runners on v0.85.1, so update your
  runners as well as the controller. A v0.85.1 runner whose controller is older fails such a job with
  `version_unsupported` and a message naming the controller upgrade, and an older runner still fails it with
  `plan_drift`.
