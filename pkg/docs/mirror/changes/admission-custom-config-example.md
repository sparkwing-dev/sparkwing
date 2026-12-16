### Docs

- **docs:** Custom admission example loads as a complete config file
  The custom policy example in `docs/admission.md` now nests its fields under
  `admission`, so a copied file selects `custom` mode instead of failing with an
  unknown `mode` key. The page also explains how to merge the fields into an
  existing `admission` section and that `custom` values apply only in `custom`
  mode.
