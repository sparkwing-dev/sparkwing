### Docs

- **sdk:** The docs say that `WithFreshInputs` sends no zero value
  The child applies the field's default. To send an explicit `false`, `0` or
  `""`, pass it with `WithFreshArgs` before `WithFreshInputs`.
