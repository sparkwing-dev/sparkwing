package main

import (
	"fmt"
	"os"
	"regexp"

	"github.com/sparkwing-dev/sparkwing/internal/repoautomation"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

var topLevelPipelinesRE = regexp.MustCompile(`(?m)^pipelines:\s*$`)

func checkYAMLConfigs(contentDir string) bool {
	blocks, err := extract(contentDir, "yaml")
	if err != nil {
		fmt.Println("yaml-config: extract error:", err)
		return false
	}

	var configs, failed int
	var failures []string
	for _, b := range blocks {
		if b.skip != "" || !topLevelPipelinesRE.MatchString(b.body) {
			continue
		}
		configs++
		if err := checkYAMLExample([]byte(b.body)); err != nil {
			failed++
			failures = append(failures, fmt.Sprintf("%s:%d\n%s", b.file, b.line, indent(err.Error())))
		}
	}

	fmt.Printf("doccheck/yaml-config: %d sparkwing.yaml block(s) -- %d valid, %d INVALID\n",
		configs, configs-failed, failed)
	if failed > 0 {
		fmt.Printf("\n%d sparkwing.yaml example(s) that fail to load or that repository automation skips:\n\n", failed)
		for _, f := range failures {
			fmt.Println(f)
		}
		return false
	}
	fmt.Fprintln(os.Stdout, "\nALL sparkwing.yaml DOC EXAMPLES PARSE AND SUIT REPOSITORY AUTOMATION")
	return true
}

func checkYAMLExample(body []byte) error {
	cfg, err := projectconfig.Parse(body)
	if err != nil {
		return err
	}
	for _, pipeline := range cfg.Pipelines {
		if pipeline.On == nil {
			continue
		}
		if err := repoautomation.Validate(pipeline.On); err != nil {
			return fmt.Errorf("pipeline %s: %w", pipeline.Name, err)
		}
	}
	return nil
}
