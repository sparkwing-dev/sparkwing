package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSparksRefusalsNameTheCommandTheUserTyped(t *testing.T) {
	root := writeSparkFixture(t, map[string]string{
		".sparkwing/sparkwing.yaml":           "pipelines: []\n",
		".sparkwing/go.mod":                   "module example.com/project/.sparkwing\n\ngo 1.26.0\n",
		"empty/README":                        "x\n",
		"library/spark.json":                  "{}",
		"broken/spark.json":                   "{",
		"duplicate/.sparkwing/sparkwing.yaml": "sparks:\n  - name: lib\n    source: example.com/lib\n    version: v1.0.0\n",
		"duplicate/.sparkwing/go.mod":         "module example.com/project/.sparkwing\n\ngo 1.26.0\n",
	})
	empty, project := filepath.Join(root, "empty"), filepath.Join(root, ".sparkwing", "sparkwing.yaml")
	manifest, duplicate := filepath.Join(root, "library", "spark.json"), filepath.Join(root, "duplicate")
	broken := filepath.Join(root, "broken", "spark.json")
	for _, tc := range []struct {
		name, directory string
		args            []string
		want            string
	}{
		{"no manifest", root, []string{"lint", "--path", empty}, "pipeline sparks lint: " + empty + " has no spark.json"},
		{"lint problems", root, []string{"lint", "--path", manifest}, "pipeline sparks lint: 4 problem(s) in " + manifest},
		{"invalid manifest", root, []string{"lint", "--path", broken}, "pipeline sparks lint: " + broken + ": invalid JSON: unexpected end of JSON input"},
		{"catalog", root, []string{"catalog", "--path", empty}, "pipeline sparks catalog: " + empty + " has no spark.json"},
		{"update", root, []string{"update"}, "pipeline sparks update: " + project + " has no libraries"},
		{"delete", root, []string{"delete", "--spark", "ghost"}, "pipeline sparks delete: " + project + ` has no library named "ghost"`},
		{"add", duplicate, []string{"add", "--source", "example.com/lib"}, "pipeline sparks add: " + filepath.Join(duplicate, ".sparkwing", "sparkwing.yaml") + " already declares lib (example.com/lib@v1.0.0)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runSparkwing(append([]string{"-C", tc.directory, "pipeline", "sparks"}, tc.args...))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("refusal = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestNewProjectFailuresNamePipelineNew(t *testing.T) {
	blocked := func(path ...string) func(dir string) error {
		return func(dir string) error {
			file := filepath.Join(append([]string{dir}, path...)...)
			return errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, nil, 0o644))
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(dir string) error
		want  string
	}{
		{"project folder", blocked(), "pipeline new: create %s: "},
		{"jobs folder", blocked("jobs"), "pipeline new: create %s/jobs: "},
		{"project file", func(dir string) error {
			return errors.Join(os.Mkdir(dir, 0o755), os.Symlink(filepath.Join(dir, "missing", "go.mod"), filepath.Join(dir, "go.mod")))
		}, "pipeline new: write %s/go.mod: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), ".sparkwing")
			if err := tc.setup(dir); err != nil {
				t.Fatal(err)
			}
			_, err := writeSkeleton(lockProject(t, dir), "example.com/project", false)
			if want := fmt.Sprintf(tc.want, dir); err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("failure = %v, want prefix %q", err, want)
			}
		})
	}
}

func TestPipelineNameRefusalNamesTheFlagAndTheValue(t *testing.T) {
	for _, name := range []string{"Build", "-build", "1build", "a--b"} {
		t.Run(name, func(t *testing.T) {
			if err := validatePipelineName(name); err == nil || !strings.HasPrefix(err.Error(), `--pipeline "`+name+`" `) {
				t.Fatalf("refusal = %v, want the flag and the value", err)
			}
		})
	}
}
