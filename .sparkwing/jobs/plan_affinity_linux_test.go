package jobs

import (
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
	nodeproto "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwingtest"
)

func TestLocalPlansSurviveReplayWithDifferentCPUAffinity(t *testing.T) {
	const childCPUs = "SPARKWING_TEST_PLAN_CPUS"
	cases := []struct {
		name, pipeline string
		args           map[string]string
	}{
		{"queued Land", "Land", map[string]string{"queued": "true", "queued-main": strings.Repeat("a", 40), "brief": "Verify plan replay"}},
		{"ordinary Land", "Land", map[string]string{"pre-push-review": "true"}},
		{"Gate", "Gate", nil},
		{"PrePush", "PrePush", nil},
	}
	if count := os.Getenv(childCPUs); count != "" {
		if got := strconv.Itoa(runtime.NumCPU()); got != count {
			t.Fatalf("child sees %s CPUs, want %s", got, count)
		}
		for _, tc := range cases {
			host := newTestHost(t, sparkwingtest.Options{Run: sparkwing.RunContext{
				Pipeline: strings.ToLower(tc.pipeline),
				Trigger:  sparkwing.TriggerInfo{Source: "local"},
			}})
			doc, err := host.Plan(t.Context(), tc.pipeline, tc.args)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if err := json.NewEncoder(os.Stdout).Encode(doc); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	taskset, err := exec.LookPath("taskset")
	if err != nil {
		t.Skip("taskset is required to set startup CPU affinity")
	}
	var mask unix.CPUSet
	if err := unix.SchedGetaffinity(0, &mask); err != nil {
		t.Fatal(err)
	}
	var cpus []string
	for cpu := 0; len(cpus) < mask.Count() && len(cpus) < 6; cpu++ {
		if mask.IsSet(cpu) {
			cpus = append(cpus, strconv.Itoa(cpu))
		}
	}
	if len(cpus) < 6 {
		t.Skip("needs six visible CPUs")
	}
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GOMAXPROCS", "6")
	readPlans := func(count int) []nodeproto.PlanDoc {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), taskset, "-c", strings.Join(cpus[:count], ","), os.Args[0], "-test.run", "^TestLocalPlansSurviveReplayWithDifferentCPUAffinity$")
		cmd.Env = append(os.Environ(), childCPUs+"="+strconv.Itoa(count))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("plan with %d CPUs: %v\n%s", count, err, out)
		}
		decoder := json.NewDecoder(strings.NewReader(string(out)))
		plans := make([]nodeproto.PlanDoc, len(cases))
		for i := range plans {
			if err := decoder.Decode(&plans[i]); err != nil {
				t.Fatalf("decode %s with %d CPUs: %v\n%s", cases[i].name, count, err, out)
			}
		}
		return plans
	}
	narrow, wide := readPlans(2), readPlans(6)
	for i, tc := range cases {
		if !reflect.DeepEqual(narrow[i], wide[i]) {
			t.Errorf("%s plan differs between two and six visible CPUs", tc.name)
		}
	}
}
