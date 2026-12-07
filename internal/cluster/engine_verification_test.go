package cluster

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/engine"
)

func TestEveryRunnerHashesTheEngineOnEveryAttempt(t *testing.T) {
	for name, shipped := range map[string]string{"runner": "", "hosted pod": engine.ShippedReleasesDirectory} {
		if !runnerEngineConfig(t.TempDir(), "v1.2.3", shipped).FullVerify {
			t.Errorf("%s resolver may skip the engine hash", name)
		}
	}
}
