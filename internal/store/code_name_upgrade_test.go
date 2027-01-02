package store

import (
	"slices"
	"strings"
	"testing"
)

func TestSchema59PostgresUpgradeAddsNoSQLiteOnlyIndex(t *testing.T) {
	i := slices.IndexFunc(schemaUpgrades, func(step schemaUpgrade) bool { return step.from == 59 })
	step := schemaUpgrades[i]
	if strings.Contains(schemaForDialect(schemaNeutral, DialectPostgres), "idx_runs_code_name") {
		t.Fatal("a fresh PostgreSQL store has the index; this test expects it to be SQLite-only")
	}
	want := slices.DeleteFunc(slices.Clone(step.statements), func(statement string) bool { return statement == codeNameIndex })
	if !slices.Equal(step.postgresStatements, want) {
		t.Fatalf("PostgreSQL upgrade statements = %q, want %q", step.postgresStatements, want)
	}
}
