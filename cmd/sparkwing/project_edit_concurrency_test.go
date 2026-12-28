package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

func goProjectFixture(registry string) map[string]string {
	return map[string]string{
		"go.mod":               "module sample-pipelines\n\ngo 1.26.0\n",
		"jobs/doc.go":          "package jobs\n",
		projectconfig.Filename: registry,
	}
}

func writeProjectFixture(t *testing.T, sparkwingDir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(sparkwingDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func lockProject(t *testing.T, sparkwingDir string) *userconfig.LockedProject {
	t.Helper()
	project, err := userconfig.LockProject(t.Context(), sparkwingDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(project.Unlock)
	return project
}

func TestConcurrentProjectEditsKeepEveryEntry(t *testing.T) {
	// safety: enough writers that an unlocked edit loses an entry on nearly every run; six lost some on each try.
	const writers = 12
	type edit struct {
		args              []string
		pipeline, library string
	}
	newPipeline := func(template string) func(string) edit {
		return func(name string) edit {
			return edit{args: []string{"pipeline", "new", "--pipeline", name, "--template", template, "-o", "plain"}, pipeline: name}
		}
	}
	addSpark := func(name string) edit {
		return edit{args: []string{"pipeline", "sparks", "add", "--source", "example.com/" + name, "-o", "plain"}, library: name}
	}
	deleteSpark := func(name string) edit {
		return edit{args: []string{"pipeline", "sparks", "delete", "--spark", name, "-o", "plain"}}
	}
	declared := "pipelines: []\nsparks:\n"
	for i := range writers {
		declared += fmt.Sprintf("  - name: entry%02d\n    source: example.com/entry%02d\n    version: latest\n", i, i)
	}
	cases := []struct {
		name    string
		project map[string]string
		edits   []func(string) edit
		ignored string
		imports bool
	}{
		{name: "go pipelines", project: goProjectFixture("pipelines: []\n"), edits: []func(string) edit{newPipeline("minimal")}, ignored: "sparkwing-pipeline\n"},
		{name: "go pipelines in a new project", edits: []func(string) edit{newPipeline("minimal")}, ignored: "sparkwing-pipeline\n"},
		{name: "typescript pipelines in a new project", edits: []func(string) edit{newPipeline("typescript")}, ignored: "node_modules/\n", imports: true},
		{name: "sparks added", project: goProjectFixture("pipelines: []\n"), edits: []func(string) edit{addSpark}},
		{name: "sparks deleted", project: goProjectFixture(declared), edits: []func(string) edit{deleteSpark}},
		{name: "pipelines and sparks together", project: goProjectFixture("pipelines: []\n"), edits: []func(string) edit{newPipeline("minimal"), addSpark}, ignored: "sparkwing-pipeline\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sparkwingDir := filepath.Join(root, ".sparkwing")
			writeProjectFixture(t, sparkwingDir, tc.project)
			// safety: npm is the fake and go is absent from PATH, so no child reaches the network.
			fakeNPM(t, 0)

			commands := make([]*exec.Cmd, writers)
			outputs := make([]bytes.Buffer, writers)
			var pipelines, libraries []string
			for i := range commands {
				e := tc.edits[i%len(tc.edits)](fmt.Sprintf("entry%02d", i))
				if e.pipeline != "" {
					pipelines = append(pipelines, e.pipeline)
				}
				if e.library != "" {
					libraries = append(libraries, e.library)
				}
				commands[i] = exec.CommandContext(t.Context(), os.Args[0], e.args...)
				commands[i].Dir = root
				// safety: writers in containers or under sudo share a checkout but not a home.
				home := t.TempDir()
				commands[i].Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home,
					"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "SPARKWING_HOME="+filepath.Join(home, "sparkwing"))
				commands[i].Stdout, commands[i].Stderr = &outputs[i], &outputs[i]
			}
			// safety: Windows keys its lock file by user profile, so there the writers must share one.
			if filepath.Separator == '\\' {
				for _, command := range commands {
					command.Env = append(command.Env, "XDG_CONFIG_HOME="+filepath.Join(root, "..", "config"))
				}
			}
			for _, command := range commands {
				if err := command.Start(); err != nil {
					t.Fatal(err)
				}
			}
			for i, command := range commands {
				if err := command.Wait(); err != nil {
					t.Errorf("%s: %v\n%s", strings.Join(command.Args[1:], " "), err, outputs[i].String())
				}
			}

			config, err := projectconfig.Load(filepath.Join(sparkwingDir, projectconfig.Filename))
			if err != nil {
				t.Fatal(err)
			}
			if config == nil {
				t.Fatal("no project file was written")
			}
			var registered, kept []string
			for _, pipeline := range config.Pipelines {
				registered = append(registered, pipeline.Name)
			}
			for _, library := range config.Sparks {
				kept = append(kept, library.Name)
			}
			slices.Sort(registered)
			slices.Sort(kept)
			if !slices.Equal(registered, pipelines) {
				t.Errorf("registered pipelines = %v, want %v", registered, pipelines)
			}
			if !slices.Equal(kept, libraries) {
				t.Errorf("declared sparks = %v, want %v", kept, libraries)
			}
			if tc.ignored != "" {
				if body, err := os.ReadFile(filepath.Join(sparkwingDir, ".gitignore")); err != nil || string(body) != tc.ignored {
					t.Errorf(".gitignore = %q, %v; want %q once", body, err, tc.ignored)
				}
			}
			var left []string
			err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
				if err == nil && strings.HasSuffix(path, ".lock") {
					left = append(left, path)
				}
				return err
			})
			if err != nil || len(left) > 0 {
				t.Errorf("lock files in the checkout: %v, %v", left, err)
			}
			if !tc.imports {
				return
			}
			entry, err := os.ReadFile(filepath.Join(sparkwingDir, "index.ts"))
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range pipelines {
				if !strings.Contains(string(entry), `import "./jobs/`+name+`.ts";`) {
					t.Errorf("index.ts does not import %s:\n%s", name, entry)
				}
			}
		})
	}
}
