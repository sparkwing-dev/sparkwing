## Update the Cloud launcher with the controller

`POST /api/v1/launcher/sync` no longer takes the
`X-Sparkwing-Launcher-Sync-Format` header, and `POST /api/v1/launcher/claim` no
longer reads `X-Sparkwing-Claim-Source-Format`. The controller treats every
Cloud launcher as if it had sent both. The launcher in v0.99.0
already sends both. Run the same version of the launcher and the controller.

A custom launcher client must read a job's source from `bootstrap_source` when
the claim carries it, and from `accepted` otherwise. It must read activated jobs
from `activated_v1` as well as `awards`.
