## Stop reading the reset field of the object store state

The object store state has no `reset` field. It was always `day`: a class that
runs out of its daily budget opens again when the day rolls. In the OpenAPI spec
it was `components.schemas.internal.controllerwire.ObjectStoreBreaker.properties.reset`.

If you generate a client from the spec, regenerate it.
