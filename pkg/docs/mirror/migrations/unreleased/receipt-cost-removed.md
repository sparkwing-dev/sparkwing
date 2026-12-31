## Stop reading cost from run receipts

`GET /api/v1/runs/{run}/receipt` no longer answers `cost`. The object always
held `"compute_cents": 0`, an empty `rate_source` and `"settled": false`.

The API spec loses `components.schemas.internal.controllerwire.Receipt.properties.cost`
and `components.schemas.internal.controllerwire.ReceiptCost`.

Drop any read of `.cost`. A `receipt_sha` recorded by an earlier release does
not match the one this release computes for the same run.
