package sparkwing

import (
	"context"
	"fmt"
	"strings"
	"testing"

	nodeproto "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestJobConcurrencyReachesPlanDocument(t *testing.T) {
	plan := NewPlan()
	group := NewConcurrencyGroup("db", ConcurrencyLimit{Capacity: 8, OnLimit: Queue})
	Job(plan, "build", func(context.Context) error { return nil }).Concurrency(group, 4)
	memberships := planDocument(plan).Jobs[0].Concurrency
	if len(memberships) != 1 || memberships[0].Group != "db" || *memberships[0].Cost != 4 || *memberships[0].Capacity != 8 {
		t.Fatalf("job concurrency = %+v", memberships)
	}
}

func TestPlanConcurrencyComposesAndReplacesGroups(t *testing.T) {
	plan := NewPlan()
	land := NewConcurrencyGroup("land", ConcurrencyLimit{Capacity: 1})
	memory := NewConcurrencyGroup("memory", ConcurrencyLimit{Capacity: 32})
	plan.Concurrency(land).Concurrency(memory, 4).Concurrency(memory, 8)
	memberships := planDocument(plan).Concurrency
	if len(memberships) != 2 || memberships[0].Group != "land" || memberships[0].Cost != nil || memberships[1].Group != "memory" || *memberships[1].Cost != 8 {
		t.Fatalf("plan concurrency = %+v", memberships)
	}
}

func TestGoConcurrencyKeepsOptionalPoliciesUnset(t *testing.T) {
	plan := NewPlan()
	group := NewConcurrencyGroup("gate", ConcurrencyLimit{Capacity: 2})
	Job(plan, "job", func(context.Context) error { return nil }).Concurrency(group)
	spec := planDocument(plan).Jobs[0].Concurrency[0]
	if spec.Scope != nil || spec.OnLimit != nil || spec.Cost != nil || spec.Capacity == nil || *spec.Capacity != 2 {
		t.Fatalf("Go declaration presence: %+v", spec)
	}
}

func TestConcurrencyCostRefusalNamesTheGroupAndItsCapacity(t *testing.T) {
	defer func() {
		text := fmt.Sprint(recover())
		for _, want := range []string{"cost 9", `node "build"`, `group "db"`, "capacity (8;"} {
			if !strings.Contains(text, want) {
				t.Errorf("panic %q does not name %q", text, want)
			}
		}
	}()
	group := NewConcurrencyGroup("db", ConcurrencyLimit{Capacity: 8})
	Job(NewPlan(), "build", func(context.Context) error { return nil }).Concurrency(group, 9)
}

func TestUnknownNamesAreReportedBack(t *testing.T) {
	_, _, planErr := sdkOperations{}.Plan(t.Context(), "no-such-pipeline", nil, nodeproto.RunContext{})
	plan := NewPlan()
	Job(plan, "build", func(context.Context) error { return nil })
	_, jobErr := sdkOperations{}.RunStep(t.Context(), plan, nodeproto.Request{Job: "no-such-job"})
	_, stepErr := sdkOperations{}.RunStep(t.Context(), plan, nodeproto.Request{Job: "build", Step: "no-such-step"})
	prepareErr := sdkOperations{}.Prepare(plan, nodeproto.Request{Job: "no-such-job"})
	for want, err := range map[string]error{"no-such-pipeline": planErr, "declared: no-such-job": jobErr, "no-such-step in job build": stepErr, "no-such-job": prepareErr} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to name %q", err, want)
		}
	}
}
