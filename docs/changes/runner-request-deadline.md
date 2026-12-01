### Fixed

- **runner:** Keep a local run when the controller takes longer than 45 seconds to answer one request
  The local runner gave up on a controller request after 45 seconds and ended the run's owner as `agent_lost`,
  although the controller often still committed the request. A local run's controller calls now wait for a slow
  answer. All attempts and retry delays share one deadline, three minutes after the call starts, with extra time
  for a held snapshot read. Claim polls and storage, log and source transfers keep the 45-second limit. An award
  whose startup outlives its lease now ends so the runner can finish draining.
