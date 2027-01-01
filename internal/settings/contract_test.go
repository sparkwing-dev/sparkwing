package settings

import "testing"

func TestSettingsHaveUniqueKeysAndOrderedSources(t *testing.T) {
	seen := map[string]bool{}
	for _, row := range table() {
		if row.Key == "" || seen[row.Key] {
			t.Errorf("incomplete or duplicate setting: %+v", row)
		}
		seen[row.Key] = true
		order := []Source{Flag, Env, sourceRun, projectPipeline, projectDefaults, code, machine, Default}
		last := -1
		for _, source := range row.Sources {
			index := -1
			for i, candidate := range order {
				if candidate == source {
					index = i
				}
			}
			if index <= last {
				t.Errorf("%s: source %q violates fixed precedence", row.Key, source)
			}
			last = index
		}
	}
}
