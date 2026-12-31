package jobs

import (
	"sort"
	"strings"
	"testing"
)

func TestWorkflowsAgreeOnOneVersionPerAction(t *testing.T) {
	type usage struct{ files []string }
	byAction := map[string]map[string]*usage{}
	for _, file := range workflowFileNames(t) {
		for _, step := range workflowUsesSteps(t, file) {
			action, sha, pinned := strings.Cut(step.uses, "@")
			if !pinned {
				continue
			}
			if byAction[action] == nil {
				byAction[action] = map[string]*usage{}
			}
			key := sha + " " + strings.TrimSpace(strings.TrimPrefix(step.comment, "#"))
			if byAction[action][key] == nil {
				byAction[action][key] = &usage{}
			}
			u := byAction[action][key]
			if len(u.files) == 0 || u.files[len(u.files)-1] != file {
				u.files = append(u.files, file)
			}
		}
	}
	if len(byAction) == 0 {
		t.Fatal("no workflow action references found; the scan matched nothing")
	}

	actions := make([]string, 0, len(byAction))
	for action := range byAction {
		actions = append(actions, action)
	}
	sort.Strings(actions)

	for _, action := range actions {
		if len(byAction[action]) == 1 {
			continue
		}
		var lines []string
		for key, u := range byAction[action] {
			lines = append(lines, key+" in "+strings.Join(u.files, ", "))
		}
		sort.Strings(lines)
		t.Errorf("%s is pinned at %d different versions:\n  %s", action, len(byAction[action]), strings.Join(lines, "\n  "))
	}
}
