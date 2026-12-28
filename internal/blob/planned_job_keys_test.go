package blob

import (
	"encoding/json"
	"math/rand"
	"testing"
	"testing/quick"

	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestEveryJobIDPlanningAcceptsHasALogKey(t *testing.T) {
	accepted := 0
	check := func(id string) bool {
		raw, err := json.Marshal(nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: id, Steps: []nodewire.StepSpec{{ID: "run"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		plan, err := nodeproto.ValidatePlan(raw, nodeproto.ValidationContext{Placement: nodeproto.PlacementLocal, Secrets: secrets.NewMasker()})
		if err != nil {
			return true
		}
		accepted++
		id = plan.Jobs[0].ID
		for _, subject := range []LogSubject{
			{Kind: LogJobAttempt, Team: "acme", RunID: "run", Attempt: &runspec.AttemptIdentity{Team: "acme", RunID: "run", NodeID: id, Attempt: 1, Generation: 1}},
			{Kind: LogOwnerUnit, Team: "acme", RunID: "run", Unit: &LogUnit{Kind: LogEval, Generation: 1, Source: &LogSource{NodeID: id, Generation: 1}}},
		} {
			key, err := LogObjectKey(subject, "r30", 1)
			if err == nil {
				_, err = logObjectLimit(key)
			}
			if err != nil {
				t.Errorf("planning accepts job %.60q but its %s log has no key: %v", id, subject.Kind, err)
				return false
			}
		}
		return true
	}
	// safety: 0x3000 is past every control, format and separator character in Unicode's first blocks.
	for r := rune(0); r <= 0x3000; r++ {
		check("a" + string(r) + "b")
		check(string(r))
	}
	alphabet := []rune("aB0_-./\\ :%\u0085\u009f\u00a0\u200b\u2028\ufeff\ufffd\U0001f600\x00\x1f\x7f")
	property := func(seed int64, size uint8) bool {
		random := rand.New(rand.NewSource(seed))
		id := make([]rune, 1+int(size)%64)
		for i := range id {
			id[i] = alphabet[random.Intn(len(alphabet))]
			if random.Intn(4) > 0 {
				id[i] = alphabet[random.Intn(6)]
			}
		}
		return check(string(id))
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 5000}); err != nil {
		t.Error(err)
	}
	if accepted < 0x3000 {
		t.Fatalf("planning accepted %d generated IDs, too few to test the property", accepted)
	}
}
