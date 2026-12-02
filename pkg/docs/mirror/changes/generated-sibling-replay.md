### Fixed

- **runner + controller:** Jobs from a generator that emits two or more jobs run again on Sparkwing Cloud and registered runners
  From v0.68.0 through v0.85.0, every job created by a generator that emitted two or more jobs failed with
  `plan_drift`, "generator replay added a job absent from the accepted expansion", when it ran on Sparkwing Cloud or
  on a registered runner, including GitHub Actions runners. A local `sparkwing run` was unaffected. The job host now
  asks the controller which jobs the accepted expansion holds, instead of reading its sibling jobs, which its award
  does not allow. Upgrade the controller and the runners together: a v0.85.1 runner whose controller is older fails
  such a job with `version_unsupported` and a message naming the controller upgrade, and an older runner still fails
  it with `plan_drift`.
