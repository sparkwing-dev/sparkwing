### Security

- **web:** Dashboard server errors no longer repeat the underlying cause
  A 5xx answer from a dashboard read carried the internal error text, which could
  quote stored values. The cause now goes only to the controller log, with secrets
  masked. A whole-run log read marks a job whose log could not be read, and the
  controller logs why. The controller also logs a fault behind a successful answer,
  such as a database failure in a degraded operator health report. A dashboard read
  that the client cancels is now recorded as 499 at info level, not as a 500 error.
