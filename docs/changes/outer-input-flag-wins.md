### Fixed

- **sdk:** A flag declared in `Inputs` after an embedded struct with the same flag now loads
  The pipeline failed with "ambiguous arguments". The field in `Inputs` now gets
  the value, as it already did when it came before the embedded struct.
