package jobs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/mod/modfile"

	nodeproto "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	sdkserve "github.com/sparkwing-dev/sparkwing/sparkwing/runtime"
)

func TestQueuedLandDispatchesHintedPackagesFirst(t *testing.T) {
	const prefix = "github.com/sparkwing-dev/sparkwing/"
	plans := []affectedTestPlan{
		{module: ".", packages: []string{prefix + "a_first", prefix + "tests/acceptance", prefix + "internal/bincache", storeTestPackage, prefix + "internal/controller", prefix + "cmd/sparkwing", prefix + "z_last"}},
		{module: ".sparkwing", packages: []string{"sparkwing-pipelines", "sparkwing-pipelines/jobs"}},
	}
	var mu sync.Mutex
	var rootCommands, pipelineCommands []string
	ctx := sdkserve.WithHostExec(newTestContext(t), func(_ context.Context, req nodeproto.ExecRequest) (sdkserve.HostExecResult, error) {
		script := strings.Join(req.Argv, " ")
		command, _, redirects := strings.Cut(script, " > ")
		if !redirects || !strings.Contains(command, "go test -json ") {
			return sdkserve.HostExecResult{}, fmt.Errorf("unexpected command: %s", command)
		}
		_, pkg, _ := strings.Cut(command, "-short -timeout "+productGoTestTimeout+" ")
		pkg = strings.Trim(pkg, "'")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(command, `cd "." &&`):
			rootCommands = append(rootCommands, pkg)
		case strings.Contains(command, `cd ".sparkwing" &&`):
			pipelineCommands = append(pipelineCommands, pkg)
		default:
			return sdkserve.HostExecResult{}, fmt.Errorf("unexpected test module: %s", command)
		}
		return sdkserve.HostExecResult{}, nil
	})
	ctx = sdkserve.DefaultOperations.Context(ctx, nodeproto.RunContext{}, nodeproto.RunnerIdentity{}, sdkserve.ServicesFrom(ctx))
	var timings goTestTimings
	if _, err := runQueuedTestPackages(ctx, plans, hostShape{cpus: 2}, t.TempDir(), &timings); err != nil {
		t.Fatal(err)
	}
	if want := []string{prefix + "cmd/sparkwing", prefix + "internal/controller", storeTestPackage, prefix + "internal/bincache", prefix + "tests/acceptance", prefix + "a_first", prefix + "z_last"}; !slices.Equal(rootCommands, want) {
		t.Errorf("root dispatch order %v, want %v", rootCommands, want)
	}
	if want := []string{"sparkwing-pipelines/jobs", "sparkwing-pipelines"}; !slices.Equal(pipelineCommands, want) {
		t.Errorf("pipeline dispatch order %v, want %v", pipelineCommands, want)
	}
}

func TestQueuedStartFirstHintsNameExistingPackages(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	directories, err := committedModuleDirs(newTestContext(t))
	if err != nil {
		t.Fatal(err)
	}
	modules := map[string]string{}
	for _, directory := range directories {
		body, err := os.ReadFile(filepath.Join(root, directory, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		modules[modfile.ModulePath(body)] = directory
	}
	for _, hint := range queuedStartFirstPackages {
		var owner string
		for module := range modules {
			if module != "" && (hint == module || strings.HasPrefix(hint, module+"/")) && len(module) > len(owner) {
				owner = module
			}
		}
		if owner == "" {
			t.Errorf("start-first hinted package %q has no committed Go module", hint)
			continue
		}
		relative := filepath.Join(modules[owner], strings.TrimPrefix(strings.TrimPrefix(hint, owner), "/"))
		if owningModule(filepath.ToSlash(relative), directories) != modules[owner] {
			t.Errorf("start-first hinted package %q moved into another module", hint)
			continue
		}
		directory := filepath.Join(root, relative)
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Errorf("start-first hinted package %q is missing: %v", hint, err)
			continue
		}
		if !slices.ContainsFunc(entries, func(entry os.DirEntry) bool { return !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") }) {
			t.Errorf("start-first hinted package %q has no Go source", hint)
		}
	}
}
