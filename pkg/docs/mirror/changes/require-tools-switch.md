### Added

- **tests:** `SPARKWING_REQUIRE_TOOLS=1` fails a repository test that reports a
  missing tool or service through `pkg/testsupport/testenv`, where it would
  otherwise skip. Some tests still skip on their own, and tests that already
  fail without a tool still do.
- **tests:** `SPARKWING_REQUIRE_PG=1` now covers every Postgres test that skips
  for an unset or blank `SPARKWING_TEST_PG_URL`, not only the schema fixtures.
