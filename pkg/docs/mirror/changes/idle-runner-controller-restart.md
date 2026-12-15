### Fixed

- **daemon:** Keep an idle local runner through a controller restart
  A runner waiting on a claim when the local controller stopped got HTTP 499,
  treated it as fatal and exited. The stop now answers HTTP 503 `unavailable`,
  so the runner retries and claims from the replacement controller. A runner
  that hangs up is still recorded as HTTP 499.
