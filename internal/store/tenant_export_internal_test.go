package store

// AllTenantTablesForTest names every tenant-owned table, for the external
// test package to check purge scope.
func AllTenantTablesForTest(dialect Dialect) []string {
	var names []string
	for _, table := range schemaTables {
		if table.Owner == schemaTenant && (!table.SQLiteOnly || dialect == DialectSQLite) {
			names = append(names, table.Name)
		}
	}
	return names
}

// RetainedTenantTablesForTest names financial tables that outlive team deletion.
func RetainedTenantTablesForTest() []string {
	var names []string
	for _, table := range schemaTables {
		if table.RetainOnTeamDeletion {
			names = append(names, table.Name)
		}
	}
	return names
}
