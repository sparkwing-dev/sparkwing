//go:build unix

package repos

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
)

func typeScriptRepo(t *testing.T, pipeline string) string {
	t.Helper()
	testenv.Tool(t, "node")
	sdk, err := filepath.Abs(filepath.Join("..", "..", "sdk", "typescript"))
	if err != nil {
		t.Fatal(err)
	}
	fixtureSDK := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixtureSDK, "package.json"), []byte(`{"name":"@sparkwing/sdk","type":"module","exports":{".":"./src/index.ts"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sdk, "src"), filepath.Join(fixtureSDK, "src")); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	dir := filepath.Join(repo, ".sparkwing")
	if err := os.MkdirAll(filepath.Join(dir, "node_modules", "@sparkwing"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fixtureSDK, filepath.Join(dir, "node_modules", "@sparkwing", "sdk")); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"package.json": `{"type":"module","main":"pipeline.ts","dependencies":{"@sparkwing/sdk":"file:` + fixtureSDK + `"}}`,
		"pipeline.ts":  pipeline,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func TestDescribeRepoRunsATypeScriptPipelineBehindTheBootstrap(t *testing.T) {
	repo := typeScriptRepo(t, `import { definePipeline, main } from "@sparkwing/sdk";
definePipeline({ name: "ts-hello", plan(plan) { plan.job("build", () => {}); } });
process.exitCode = await main();
`)
	got, err := describeRepo(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if names := pipelineNames(got.Presentation().Pipelines); len(names) != 1 || names[0] != "ts-hello" {
		t.Fatalf("pipelines = %v", names)
	}
	if names, err := PipelineNamesForRepo(t.Context(), repo); err != nil || len(names) != 1 || names[0] != "ts-hello" {
		t.Fatalf("PipelineNamesForRepo = %v, %v", names, err)
	}
}
