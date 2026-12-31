package store

import (
	"path/filepath"
	"testing"
)

func TestHostedIntegrityOptInsAreCapturedAtStartup(t *testing.T) {
	for _, opt := range []struct {
		name string
		read func(*Store) bool
	}{
		{"SPARKWING_BOUNDED_SCHEDULING", func(s *Store) bool { return s.boundedScheduling }},
		{"SPARKWING_COMPACT_EXCHANGE", func(s *Store) bool { return s.compactExchange }},
	} {
		t.Run(opt.name, func(t *testing.T) {
			for _, value := range []string{"", "1", "unknown"} {
				t.Run("value="+value, func(t *testing.T) {
					t.Setenv(opt.name, value)
					s, err := Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := s.Close(); err != nil {
							t.Error(err)
						}
					})
					want := value == "1"
					if opt.read(s) != want {
						t.Fatalf("startup with %q: want enabled=%v", value, want)
					}
					if want {
						t.Setenv(opt.name, "")
					} else {
						t.Setenv(opt.name, "1")
					}
					if opt.read(s) != want {
						t.Fatal("changing the environment changed an open store")
					}
				})
			}
		})
	}
}
