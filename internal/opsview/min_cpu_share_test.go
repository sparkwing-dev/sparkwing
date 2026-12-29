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
		for _, view := range []struct{ got, want string }{
			{pretty.String(), "minimum CPU share: external load leaves at least 3 cores on offer"},
			{plain.String(), "min-cpu-share\t3\n"},
			{AdmissionWaitLine(state, waiter), "reserved 2, external 9.50, minimum share 3)"},
		} {
			if strings.Contains(view.got, view.want) != (share > 0) {
				t.Errorf("share %v: want %q shown = %t in:\n%s", share, view.want, share > 0, view.got)
			}
		}
	}
}
