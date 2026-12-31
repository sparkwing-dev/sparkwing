### Fixed

- **chart:** A missing `controller.externalURL` fails the render
  A default `sparkwing-full` install rendered, then the controller refused to
  start. The render fails and names `controller.externalURL` when it is empty
  and either `controller.dataStore.s3URL` is empty or `controller.deployment`
  is `cloud`. The check is skipped when `controller.extraArgs` is not empty. Set
  the value to the address runners use to reach the controller.
