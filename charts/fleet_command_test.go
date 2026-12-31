package charts

import (
	"os"
	"regexp"
	"testing"

	"k8s.io/apimachinery/pkg/labels"
)

func TestFleetPageCommandSelectsTheRunnerDeployment(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: renders the runner chart twice; the fast class runs under -short")
	}
	page, err := os.ReadFile("../web/src/app/cluster/page.tsx")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`kubectl get deploy --all-namespaces -l '([^']+)'`).FindSubmatch(page)
	if match == nil {
		t.Fatal("the Fleet page shows no kubectl command with a label selector")
	}
	selector, err := labels.Parse(string(match[1]))
	if err != nil {
		t.Fatal(err)
	}
	for component, sets := range map[string][]string{"runner": nil, "launcher": poolLauncherSettings()} {
		t.Run(component, func(t *testing.T) {
			resources := renderedResources(t, helmRenderAll(t, "./sparkwing-runner-bundle", "ci", "builds", sets...))
			deployment := componentResource(t, resources, "Deployment", component)
			if !selector.Matches(labels.Set(deployment.Metadata.Labels)) {
				t.Errorf("selector %q misses Deployment %s labeled %v", selector, deployment.Metadata.Name, deployment.Metadata.Labels)
			}
		})
	}
}
