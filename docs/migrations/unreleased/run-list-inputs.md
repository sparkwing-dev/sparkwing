## Upgrade the store in place to schema baseline 55

Back up the store before upgrading from schema 54. Stop all older controllers,
then start one controller with the new binary and allow it to finish before starting other replicas. The upgrade
reads each run's request and retry history once to store the fields displayed
by run lists. SQLite also builds indexes for listing inputs, pipelines and
branches. Allow space for the new data, the transaction and, on SQLite, the
automatic pre-upgrade backup. PostgreSQL
blocks concurrent access to the runs table while the upgrade transaction holds
its table lock.

For Helm installations, the controller's startup probe allows about 90 seconds.
Time the upgrade on a restored copy. If it approaches that limit, extend the
probe for the first controller before starting it. With all controller replicas
stopped, set `namespace` and `deployment` to the release namespace and
controller Deployment name. Upgrade to the target chart and image with `controller.replicas=0`,
preserving the release's other settings. For example, a one-hour startup budget
at the chart's three-second probe interval uses 1,200 attempts.

```sh
kubectl -n "$namespace" patch deployment "$deployment" --type=strategic -p \
  '{"spec":{"progressDeadlineSeconds":3900,"template":{"spec":{"containers":[{"name":"controller","startupProbe":{"failureThreshold":1200}}]}}}}'
kubectl -n "$namespace" scale deployment "$deployment" --replicas=1
kubectl -n "$namespace" rollout status deployment/"$deployment" --timeout=65m
```

Choose a budget longer than the rehearsal. Hold automatic rollbacks and
reconciliation until the controller is ready. Restore the chart's usual progress deadline, probe
threshold and replica count after the upgrade commits.

To return to the older controller, stop the new version and restore the
pre-upgrade backup. Runs and updates recorded after that backup are lost.
