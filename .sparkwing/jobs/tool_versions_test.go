package jobs

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

type toolPin struct {
	site    string
	tool    string
	version string
}

var (
	postgresImage  = regexp.MustCompile(`postgres:([0-9]+(?:\.[0-9]+)*)`)
	postgresClient = regexp.MustCompile(`postgresql-client-([0-9]+)`)
	golangImage    = regexp.MustCompile(`golang:([0-9]+(?:\.[0-9]+)*)`)
	commandVersion = regexp.MustCompile(`@v?([0-9]+(?:\.[0-9]+)*)\b`)
)

var toolCommands = map[string]string{
	"gitleaks":          gitleaksModule,
	"actionlint":        actionlintCommand,
	"markdownlint-cli2": markdownlintCommand,
}

var toolSetupActions = map[string]struct{ tool, input string }{
	"actions/setup-go":              {"golang", "go-version"},
	"actions/setup-node":            {"nodejs", "node-version"},
	"pnpm/action-setup":             {"pnpm", "version"},
	"golangci/golangci-lint-action": {"golangci-lint", "version"},
	"hashicorp/setup-terraform":     {"terraform", "terraform_version"},
	"azure/setup-helm":              {"helm", "version"},
}

func TestToolVersionsMatchCI(t *testing.T) {
	declared := map[string]string{}
	for _, line := range strings.Split(readHostedCIFile(t, ".tool-versions"), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 {
			declared[fields[0]] = fields[1]
		}
	}

	pins := workflowToolPins(t)
	for tool, command := range toolCommands {
		m := commandVersion.FindStringSubmatch(command)
		if m == nil {
			t.Errorf("a pipeline job runs %q, which names no version of %s; pin one", command, tool)
			continue
		}
		pins = append(pins, toolPin{"a pipeline job", tool, m[1]})
	}
	for _, name := range []string{"build/Dockerfile.binary", "build/Dockerfile.runner"} {
		images := golangImage.FindAllStringSubmatch(readHostedCIFile(t, name), -1)
		if len(images) == 0 {
			t.Errorf("%s names no golang image; teach this test how it installs Go", name)
		}
		for _, m := range images {
			pins = append(pins, toolPin{name, "golang", m[1]})
		}
	}

	otherThanTests := map[toolPin]bool{
		{"release.yaml/dashboard", "nodejs", "20"}: false,
		{"security.yaml/scan", "nodejs", "20"}:     false,
	}
	seen := map[string]bool{}
	for _, pin := range pins {
		seen[pin.tool] = true
		if _, ok := otherThanTests[pin]; ok {
			otherThanTests[pin] = true
			continue
		}
		have := declared[pin.tool]
		if have != pin.version && !strings.HasPrefix(have, pin.version+".") {
			t.Errorf("%s uses %s %q and .tool-versions says %q; change one so that they agree", pin.site, pin.tool, pin.version, have)
		}
	}
	for pin, used := range otherThanTests {
		if !used {
			t.Errorf("%s no longer uses %s %s; delete its exception", pin.site, pin.tool, pin.version)
		}
	}
	for tool := range declared {
		if !seen[tool] {
			t.Errorf(".tool-versions lists %s and no CI pin was found for it; remove the line or teach this test where CI pins it", tool)
		}
	}
}

func TestReleaseScanUsesTheSecurityScanGovulncheck(t *testing.T) {
	const script = "bin/check-release-binary-vulnerabilities.sh"
	want := []string{govulncheckModule}
	if got := regexp.MustCompile(`golang\.org/x/vuln/cmd/govulncheck@[\w.-]+`).FindAllString(readHostedCIFile(t, script), -1); !slices.Equal(got, want) {
		t.Errorf("%s runs %q and the security scan runs %q; change one so that they agree", script, got, want)
	}
}

func workflowToolPins(t *testing.T) []toolPin {
	t.Helper()
	var pins []toolPin
	for _, file := range workflowFileNames(t) {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/"+file)), &doc); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		jobs := mappingValue(&doc, "jobs")
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			site, job := file+"/"+jobs.Content[i].Value, jobs.Content[i+1]
			if services := mappingValue(job, "services"); services != nil {
				for j := 1; j < len(services.Content); j += 2 {
					if image := mappingValue(services.Content[j], "image"); image != nil {
						pins = appendPostgresPins(pins, site, postgresImage, image.Value)
					}
				}
			}
			steps := mappingValue(job, "steps")
			if steps == nil {
				continue
			}
			for _, step := range steps.Content {
				if run := mappingValue(step, "run"); run != nil {
					pins = appendPostgresPins(pins, site, postgresClient, run.Value)
				}
				uses := mappingValue(step, "uses")
				if uses == nil {
					continue
				}
				action, _, _ := strings.Cut(uses.Value, "@")
				setup, ok := toolSetupActions[action]
				if !ok {
					continue
				}
				with := mappingValue(step, "with")
				input := mappingValue(with, setup.input)
				if input == nil {
					t.Errorf("%s: %s names no %s; give it one so that it can be compared with .tool-versions", site, action, setup.input)
					continue
				}
				version := input.Value
				if name, ok := strings.CutPrefix(version, "${{ env."); ok {
					value := mappingValue(mappingValue(job, "env"), strings.TrimSuffix(name, " }}"))
					if value == nil {
						t.Errorf("%s: %s reads %s, which the job env does not set", site, action, version)
						continue
					}
					version = value.Value
				}
				pins = append(pins, toolPin{site, setup.tool, strings.TrimPrefix(version, "v")})
			}
		}
	}
	return pins
}

func appendPostgresPins(pins []toolPin, site string, version *regexp.Regexp, text string) []toolPin {
	for _, m := range version.FindAllStringSubmatch(text, -1) {
		pins = append(pins, toolPin{site, "postgres", m[1]})
	}
	return pins
}
