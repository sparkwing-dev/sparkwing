package cluster

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
)

func TestOnlyPersonalRunnersSkipTheEngineRehash(t *testing.T) {
	yes, no := true, false
	for name, test := range map[string]struct {
		config userconfig.RunnerConfig
		full   bool
	}{
		"shared runner":                         {userconfig.RunnerConfig{Repos: []string{"github.com/acme/api"}, LocalAdmission: &no}, true},
		"shared runner sharing local admission": {userconfig.RunnerConfig{Repos: []string{"github.com/acme/api"}, LocalAdmission: &yes}, true},
		"service-user runner":                   {userconfig.RunnerConfig{LocalAdmission: &no}, true},
		"runner enrolled before the field":      {userconfig.RunnerConfig{}, true},
		"personal runner":                       {userconfig.RunnerConfig{LocalAdmission: &yes}, false},
	} {
		t.Run(name, func(t *testing.T) {
			full := runnerVerifiesEngineFully(test.config)
			if full != test.full {
				t.Fatalf("full verification = %t, want %t", full, test.full)
			}
			if config := runnerEngineConfig(t.TempDir(), "v1.2.3", full, ""); config.FullVerify != test.full {
				t.Fatalf("resolver config FullVerify = %t, want %t", config.FullVerify, test.full)
			}
		})
	}
}
