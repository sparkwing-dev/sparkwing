package nodehost

import (
	"encoding/json"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

var twoStepJob = []nodewire.StepSpec{{ID: "install"}, {ID: "verify", Needs: []string{"install"}}}

var stepSelections = []struct {
	name  string
	set   func(*runspec.Options)
	whole bool
}{
	{name: "no selection", set: func(*runspec.Options) {}, whole: true},
	{name: "dry run", set: func(o *runspec.Options) { o.DryRun.Value = true }},
	{name: "start after the first step", set: func(o *runspec.Options) { o.StartAt.Value = "verify" }},
	{name: "stop before the last step", set: func(o *runspec.Options) { o.StopAt.Value = "install" }},
	{name: "bounds in another job", set: func(o *runspec.Options) { o.StartAt.Value, o.StopAt.Value = "compile", "package" }, whole: true},
	{name: "bounds at both ends", set: func(o *runspec.Options) { o.StartAt.Value, o.StopAt.Value = "install", "verify" }, whole: true},
}

func selectSteps(t *testing.T, input *NodeInput, set func(*runspec.Spec)) {
	t.Helper()
	var spec runspec.Spec
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	set(&spec)
	body, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	input.Accepted.Spec = body
}
