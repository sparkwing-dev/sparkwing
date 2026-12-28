### Added

- **tests:** `SPARKWING_REQUIRE_TOOLS=1` fails tests that skip for a missing tool
  It covers a repository test that reports a missing tool or service through
  `pkg/testsupport/testenv`. Some tests still skip on their own, and tests that already
  fail without a tool still do.
- **tests:** `SPARKWING_REQUIRE_PG=1` now covers every Postgres test
  It used to cover only the schema fixtures. It now fails any test that skips for
  an unset or blank `SPARKWING_TEST_PG_URL`.
