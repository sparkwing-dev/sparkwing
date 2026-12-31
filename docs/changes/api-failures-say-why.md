### Fixed

- **api:** Enabling repository automation answers 503 when GitHub cannot be read
  `PUT /api/v1/team/github-app/automation` answered 422, as if the request were
  wrong. It now answers 503 with the documented error body, code `unavailable`,
  and the controller log says why the read failed. The preview and the webhook
  log the cause too.
