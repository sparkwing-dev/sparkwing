package blob

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestJobLogDirectoriesAreStorableAndDistinctOnEveryFilesystem(t *testing.T) {
	names := []string{"build", "Build", "BUILD", "bUILD", strings.Repeat("a", 255), strings.Repeat("a", 256), strings.Repeat("a", 5000), strings.Repeat("A", 5000), strings.Repeat("_", 86), "É", "é", "K", "k"}
	for _, kind := range []string{"jobs", "units/eval"} {
		t.Run(kind, func(t *testing.T) {
			seen := map[string]string{}
			for _, name := range names {
				subject := LogSubject{Kind: LogJobAttempt, Team: "acme", RunID: "run", Attempt: &runspec.AttemptIdentity{Team: "acme", RunID: "run", NodeID: name, Attempt: 1, Generation: 1}}
				if kind == "units/eval" {
					subject = LogSubject{Kind: LogOwnerUnit, Team: "acme", RunID: "run", Unit: &LogUnit{Kind: LogEval, Generation: 1, Source: &LogSource{NodeID: name, Generation: 1}}}
				}
				key, err := LogObjectKey(subject, "r30", 1)
				if err != nil {
					t.Fatal(err)
				}
				dir, _, _ := strings.Cut(strings.TrimPrefix(key, "logs/r30/teams/acme/runs/run/"+kind+"/"), "/")
				if len(dir) > 255 {
					t.Errorf("job %.20q (%d bytes): directory is %d bytes, more than a filesystem stores", name, len(name), len(dir))
				}
				folded := strings.ToLower(dir)
				if other, taken := seen[folded]; taken {
					t.Errorf("jobs %.20q and %.20q share directory %.40q on a case-insensitive filesystem", other, name, folded)
				}
				seen[folded] = name
			}
		})
	}
}
