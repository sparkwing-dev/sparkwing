## Replace the `classic` admission mode

`classic` is removed, and `auto` is the default. If your
`~/.config/sparkwing/config.yaml` names `classic`, the new release refuses the
file and the local controller does not start until you change it. Edit the file
before you upgrade.

Before:

```yaml
admission:
  mode: classic
```

After:

```yaml
admission:
  mode: auto
```

You can also delete the `mode` line. If the file has no `mode`, no edit is
needed, but the machine moves from `classic` to `auto` when the controller
restarts. Queued and running work is kept, and queued jobs are put in `auto` order.

To keep the closest match to the old order, use `custom` with class weighting,
priority aging, delay budgets and the burst lane turned off:

```yaml
admission:
  mode: custom
  custom:
    aging_every: 0
    priority_aging_after: 0
    backfill_delay: {critical: 0s, interactive: 0s, normal: 0s, batch: 0s}
    interactive_burst: {cores: 0}
```

See [Local admission policy](../admission.md) for what each setting does.
