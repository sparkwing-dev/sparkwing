package critpath

import (
	"maps"
	"testing"
)

func TestRankIsDepthWithoutMeasurements(t *testing.T) {
	got := Rank([]Node{
		{ID: "check"},
		{ID: "compile"},
		{ID: "test", Deps: []string{"compile"}},
		{ID: "package", Deps: []string{"test", "check", "finished-earlier"}},
	})
	want := map[string]int64{"check": 2, "compile": 3, "test": 2, "package": 1}
	if !maps.Equal(got, want) {
		t.Fatalf("ranks = %v, want %v", got, want)
	}
}

func TestRankTerminatesOnACycle(t *testing.T) {
	got := Rank([]Node{{ID: "a", Deps: []string{"b"}}, {ID: "b", Deps: []string{"a"}}, {ID: "c", Deps: []string{"c"}}})
	if len(got) != 3 || got["c"] != 1 {
		t.Fatalf("ranks = %v", got)
	}
}
