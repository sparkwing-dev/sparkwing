package wingd

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/fssecure"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func writeAdmissionConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	indented := "admission:\n  " + strings.ReplaceAll(strings.TrimSuffix(body, "\n"), "\n", "\n  ") + "\n"
	if err := fssecure.WriteFile(path, []byte(indented)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPARKWING_CONFIG", path)
	return path
}

func TestResolveAdmissionPolicyDefaultsToAuto(t *testing.T) {
	want := AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))
	policy, source, err := ResolveAdmissionPolicy()
	if err != nil || source != "default" || !reflect.DeepEqual(policy, want) {
		t.Fatalf("no config file: policy/source = %+v %q, %v", policy, source, err)
	}
	path := writeAdmissionConfig(t, "budget: 50%\n")
	policy, source, err = ResolveAdmissionPolicy()
	if err != nil || source != path || !reflect.DeepEqual(policy, want) {
		t.Fatalf("admission section without a mode: policy/source = %+v %q, %v", policy, source, err)
	}
	for _, unset := range []*AdmissionPolicy{nil, {}} {
		if got := (Config{AdmissionPolicy: unset}).admissionPolicy(); !reflect.DeepEqual(got, want) {
			t.Fatalf("daemon policy for %+v = %+v, want auto", unset, got)
		}
	}
}

func TestResolveAdmissionPolicyAutoEnablesAdaptiveScheduling(t *testing.T) {
	writeAdmissionConfig(t, "mode: auto\n")
	policy, _, err := ResolveAdmissionPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if policy.Mode != admission.ModeAuto || policy.Scheduling.AgingEvery == 0 || policy.Scheduling.Burst.MaxCores == 0 {
		t.Fatalf("auto policy = %+v", policy)
	}
}

func TestResolveAdmissionPolicyCustomBounds(t *testing.T) {
	content := "mode: custom\ncustom:\n  backfill_delay:\n    interactive: 750ms\n  class_weight:\n    interactive: 20\n  aging_every: 3\n  priority_aging_after: 9\n  interactive_burst:\n    cores: 0.5\n    max_p99: 1500ms\n    min_samples: 5\n"
	writeAdmissionConfig(t, content)
	policy, _, err := ResolveAdmissionPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if policy.Mode != admission.ModeCustom {
		t.Fatalf("policy = %+v", policy)
	}
	if got := policy.Scheduling.BackfillDelay[admission.ClassInteractive]; got != 750*time.Millisecond {
		t.Fatalf("interactive delay = %s", got)
	}
	if policy.Scheduling.ClassWeight[admission.ClassInteractive] != 20 || policy.Scheduling.AgingEvery != 3 || policy.Scheduling.PriorityAgingAfter != 9 {
		t.Fatalf("custom scheduling = %+v", policy.Scheduling)
	}
	if policy.Scheduling.Burst.MaxCores != 0.5 || policy.Scheduling.Burst.MaxP99 != 1500*time.Millisecond || policy.Scheduling.Burst.MinSamples != 5 {
		t.Fatalf("interactive burst = %+v", policy.Scheduling.Burst)
	}
}

func TestAutoBurstAdmissionByHistory(t *testing.T) {
	policy := AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
	for _, tc := range []struct {
		name    string
		cores   float64
		p99     int64
		samples int
		memory  uint64
		want    admission.DecisionKind
	}{
		{"normal short job", 1, 5000, 3, 0, admission.DecisionGranted},
		{"too few samples", 1, 1000, 2, 0, admission.DecisionQueued},
		{"too many cores", 2, 1000, 3, 0, admission.DecisionQueued},
		{"too long", 1, 30001, 3, 0, admission.DecisionQueued},
		{"memory full", 1, 1000, 3, 1, admission.DecisionQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger, err := admission.New(admission.Config{TotalCores: 4, TotalMemoryBytes: 1024, Scheduling: policy.Scheduling})
			if err != nil {
				t.Fatal(err)
			}
			holder, _, err := ledger.Submit(admission.Request{ID: "holder", Cores: 4, MemoryBytes: 1024})
			if err != nil || holder.Kind != admission.DecisionGranted {
				t.Fatalf("fill ledger: %v, %v", holder.Kind, err)
			}
			history := &wingwire.AdmissionRequest{Class: "normal", ExpectedP99MS: tc.p99, SampleCount: tc.samples}
			request := admission.Request{
				ID: "job", Class: "normal", Cores: tc.cores,
				MemoryBytes: tc.memory, ExpectedP99MS: tc.p99,
				BurstCores: policy.burstEligible(history, wingwire.HostResources{Cores: tc.cores}),
			}
			got, _, err := ledger.Submit(request)
			if err != nil || got.Kind != tc.want {
				t.Fatalf("admission = %v, %v; want %v", got.Kind, err, tc.want)
			}
		})
	}
}

func TestBurstEligibilityRejectsClampedCoresAndDurationOverflow(t *testing.T) {
	policy := AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
	oneCore := wingwire.HostResources{Cores: 1}
	request := wingwire.AdmissionRequest{Resources: wingwire.HostResources{Cores: 2}, ExpectedP99MS: 5000, SampleCount: 3}
	if policy.burstEligible(&request, oneCore) {
		t.Fatal("a two-core request became eligible after clamping")
	}
	request.Resources = oneCore
	request.ExpectedP99MS = 1 << 62
	if policy.burstEligible(&request, oneCore) {
		t.Fatal("an overflowing duration became eligible")
	}
	request.ExpectedP99MS = 30000
	for _, mode := range []admission.Mode{admission.ModeOff, ""} {
		policy.Mode = mode
		if policy.burstEligible(&request, oneCore) {
			t.Fatalf("mode %q enabled burst", mode)
		}
	}
	policy.Mode, policy.Scheduling.Burst.MaxCores = admission.ModeCustom, 0
	if policy.burstEligible(&request, oneCore) || policy.measuredP99(&request) != 30000 {
		t.Fatalf("with the lane off: burst = %t, p99 = %d; want no burst and the p99 that backfill needs", policy.burstEligible(&request, oneCore), policy.measuredP99(&request))
	}
}

func TestResolveAdmissionPolicyMinCPUShare(t *testing.T) {
	for body, want := range map[string]float64{"mode: auto\n": 0, "min_cpu_share: 0%\n": 0, "min_cpu_share: 25%\n": 0.25, "mode: auto\nmin_cpu_share: 100%\n": 1} {
		writeAdmissionConfig(t, body)
		policy, _, err := ResolveAdmissionPolicy()
		if err != nil || policy.MinCPUShare != want {
			t.Errorf("%q: share = %v, err = %v, want %v", body, policy.MinCPUShare, err, want)
		}
	}
}
