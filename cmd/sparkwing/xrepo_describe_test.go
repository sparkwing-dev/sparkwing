package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestXrepoListNamesPipelinesWithoutBuildingThem(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	t.Setenv("SPARKWING_HOME", t.TempDir())
	t.Setenv("GOWORK", "off")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	marker := filepath.Join(t.TempDir(), "describes")
	var registry strings.Builder
	registry.WriteString("fallback_paths: []\nrepos:\n")
	for i := range 2 {
		root := t.TempDir()
		if _, err := runGit(root, "init", "-q"); err != nil {
			t.Fatal(err)
		}
		sw := filepath.Join(root, ".sparkwing")
		writeRepoFile(t, filepath.Join(sw, "go.mod"), fmt.Sprintf("module example.com/fixture%d\ngo 1.26\n", i))
		writeRepoFile(t, filepath.Join(sw, "main.go"), strings.ReplaceAll(`package main
import("bufio";"fmt";"os")
func main(){ f,err:=os.OpenFile(os.Getenv("SPARKWING_TEST_DESCRIBES"),os.O_CREATE|os.O_WRONLY|os.O_APPEND,0600);if err!=nil{panic(err)};fmt.Fprintln(f,"describe");f.Close();_,_=bufio.NewReader(os.NewFile(3,"requests")).ReadString('\n');fmt.Fprintln(os.NewFile(4, "frames"), "{\"reply\":\"1\",\"ok\":true,\"result\":{\"protocol\":2,\"sdk\":{\"language\":\"go\",\"version\":\"fixture\"}}}"); _, _ = bufio.NewReader(os.NewFile(3, "requests")).ReadString('\n'); fmt.Fprintln(os.NewFile(4, "frames"), "{\"reply\":\"2\",\"ok\":true,\"result\":{\"pipelines\":[{\"name\":\"demo\",\"args\":[]}]}}") }
`, `os.Getenv("SPARKWING_TEST_DESCRIBES")`, fmt.Sprintf("%q", marker)))
		writeRepoFile(t, filepath.Join(sw, "sparkwing.yaml"), "pipelines:\n  - name: demo\n    entrypoint: demo\n")
		if _, err := runGit(root, "add", "."); err != nil {
			t.Fatal(err)
		}
		if _, err := runGit(root, "-c", "core.hooksPath="+t.TempDir(), "-c", "commit.gpgsign=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture"); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&registry, "  - path: %s\n", root)
	}
	writeRegistry(t, filepath.Join(t.TempDir(), "config.yaml"), registry.String())
	out := captureStdout(t, func() {
		if err := runReposListArgs([]string{"--checkouts", "-o", "json"}); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Count(out, "demo") != 2 {
		t.Fatalf("each repository must list its pipeline: %s", out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("listing ran a pipeline: %v", err)
	}
}
