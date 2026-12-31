package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModuleGoModAbsolutizesRelativeReplacePath(t *testing.T) {
	got, err := moduleGoMod(".")
	if err != nil {
		t.Fatalf("moduleGoMod: %v", err)
	}

	const prefix = "replace github.com/sparkwing-dev/sparkwing/sparkwing => "
	var target string
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, prefix) {
			target = strings.TrimPrefix(line, prefix)
		}
	}
	if target == "" {
		t.Fatalf("no replace directive in:\n%s", got)
	}
	if !filepath.IsAbs(target) {
		t.Fatalf("replace target %q is not absolute; a relative path resolves against the temp dir and breaks tidy", target)
	}
}

func TestModuleGoModUsesSDKUnderAbsoluteRepositoryPath(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "repo")
	got, err := moduleGoMod(abs)
	if err != nil {
		t.Fatalf("moduleGoMod: %v", err)
	}
	if !strings.Contains(got, "=> "+filepath.Join(abs, "sparkwing")+"\n") {
		t.Fatalf("absolute SDK path not preserved in:\n%s", got)
	}
}

func TestGoBlocksReportRemovedSDKSymbols(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	content := t.TempDir()
	if err := os.WriteFile(filepath.Join(content, "guide.md"), []byte("```go\nsw.NoSuchPublicSDKFunction()\n```\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if checkGoBlocks(content, root) {
		t.Fatal("removed SDK symbol passed the documentation compiler")
	}
}

func TestWriteModuleRefusesAnSDKThatDoesNotCompile(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, "sparkwing"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"go.mod": "module github.com/sparkwing-dev/sparkwing/sparkwing\n\ngo 1.25.0\n",
		"sdk.go": "package sparkwing\n\nvar broken int = \"text\"\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, "sparkwing", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeModule(t.TempDir(), repo); err == nil || !strings.Contains(err.Error(), "sdk.go") {
		t.Fatalf("error = %v, want the SDK's compile error", err)
	}
}

func TestGoBlocksCountACorrectExampleAsClean(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	content := t.TempDir()
	if err := os.WriteFile(filepath.Join(content, "guide.md"), []byte("```go\nvar _ sw.Plan\n```\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stdout := os.Stdout
	t.Cleanup(func() { os.Stdout = stdout })
	os.Stdout = out
	ok := checkGoBlocks(content, root)
	report, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !ok || !strings.Contains(string(report), "1 SDK-clean, 0 partial") {
		t.Fatalf("report = %s, want one clean block", report)
	}
}
