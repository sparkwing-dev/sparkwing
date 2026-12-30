### Docs

- **docs:** Failure, security and pipeline pages describe what the engine does
  The failure reason table lists the reasons runs really record, such as
  `sdk_error` and `deadline_exceeded`. Text about `log_excerpt` fields,
  `state_write_failed` warnings and `oom_killed` detection is gone, because
  those features do not exist. The security page no longer describes an
  authentication cache or a listener-wide login budget, `docs/pipelines.md`
  lists every pipeline key and names `FailurePolicy`, and the protocol page says
  which Windows batch arguments are refused.
- **docs:** `Failure.Err` is documented as an `*apierr.Error`
  It carries a code and a masked message, so `errors.Is` and `errors.As` do not
  match the error a job or its `Verify` check returned.
