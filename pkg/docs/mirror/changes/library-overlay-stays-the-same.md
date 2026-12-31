### Fixed

- **sparks:** A run no longer rewrites an unchanged module overlay
  With two or more libraries missing from `go.mod`, a run could rewrite the
  unchanged module overlay and run `go mod download` again.
- **sparks:** On Windows, git ignores the generated overlay files
  In a repository whose pipeline directory is not named `.sparkwing`, the
  `.gitignore` lines used backslashes, so git still listed the files.
