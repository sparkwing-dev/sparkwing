## Delete removed chart values

The `sparkwing-full` chart no longer has `controller.replicas`. It always runs
one controller replica, so `controller.replicas: 0` no longer stops the
controller. To stop it, scale the controller Deployment to zero with `kubectl`.
The next `helm upgrade` starts it again.

The chart also no longer checks for values that earlier releases removed. It
ignores them and prints no message.

Delete `web`, `controller.logs`, `controller.githubWebhookSecret`,
`controller.githubStatusToken`, `controller.requireAuth`,
`controller.allowOpenBootstrap`, `controller.replicas` and
`ingress.allowInsecure` from your values file.

The controller still always runs with `--require-auth`, and any ingress the
chart creates still needs TLS.
