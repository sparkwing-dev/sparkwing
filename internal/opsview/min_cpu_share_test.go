package opsview

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestMinCPUShareExplainsCapacityOnlyWhenSet(t *testing.T) {
	for _, share := range []float64{0, 3} {
		waiter := wingwire.Waiter{Position: 1, Resources: wingwire.HostResources{Cores: 4}}
		state := wingwire.QueueState{
			Resources: []wingwire.ResourceState{{Key: "cores", Capacity: 10, Held: 1, Reserved: 2, External: 9.5, ExternalSource: wingwire.ExternalMeasured, MinShare: share, Available: 2}},
			Waiters:   []wingwire.Waiter{waiter},
		}
		var pretty, plain bytes.Buffer
		if err := renderQueuePrettyAt(&pretty, state, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if err := renderQueuePlain(&plain, state, time.Time{}); err != nil {
			t.Fatal(err)
		}
		for _, view := range []struct{ got, label, value string }{
			{pretty.String(), "minimum CPU share", ": external load leaves at least 3 cores on offer"},
			{plain.String(), "min-cpu-share", "\t3\n"},
			{AdmissionWaitLine(state, waiter), "minimum share", " 3)"},
		} {
			if share > 0 && !strings.Contains(view.got, view.label+view.value) || share == 0 && strings.Contains(view.got, view.label) {
				t.Errorf("share %v: want %q shown = %t in:\n%s", share, view.label+view.value, share > 0, view.got)
			}
		}
	}
}
