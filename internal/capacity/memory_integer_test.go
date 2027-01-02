package capacity

import (
	"math"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func TestMemoryChargeIntegers(t *testing.T) {
	for _, memory := range []int64{9007199254740993, math.MaxInt64} {
		profile := &store.PipelineProfile{CPUMeasured: true, PrevPeakMemoryBytes: memory}
		if got := Resolve(profile, 4); got.MemoryBytes != memory {
			t.Errorf("memory = %d, want %d", got.MemoryBytes, memory)
		}
	}
}
