### Removed

- **cli (Breaking):** `sparkwing pipeline upgrade` needs a target engine that has `pipeline show`
  It no longer falls back to `pipeline describe`, which older engines used.
