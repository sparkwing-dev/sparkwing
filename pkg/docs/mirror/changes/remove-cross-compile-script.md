### Removed

- **build:** `bin/cross-compile.sh` is deleted
  The release workflow builds the published binaries; build one target with
  `GOOS=<os> GOARCH=<arch> go build -o <path> ./cmd/sparkwing`.
