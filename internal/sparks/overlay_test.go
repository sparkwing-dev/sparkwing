package sparks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeGoMod(t *testing.T, dir string, requires map[string]string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("module example.com/consumer\n\ngo 1.25\n\n")
	if len(requires) > 0 {
		b.WriteString("require (\n")
		for mod, ver := range requires {
			b.WriteString("\t")
			b.WriteString(mod)
			b.WriteString(" ")
			b.WriteString(ver)
			b.WriteString("\n")
		}
		b.WriteString(")\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fakeGoBin(t *testing.T) {
	t.Helper()
	if bin, ok := nativeSparksGo(t, "", ""); ok {
		t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		return
	}
	dir := t.TempDir()
	script := `#!/bin/sh
# no-op; touch the sum file for the -modfile arg so behavior is realistic.
for arg in "$@"; do
  case "$arg" in
    -modfile=*)
      mod="${arg#-modfile=}"
      sum="${mod%.mod}.sum"
      : > "$sum"
      ;;
  esac
done
exit 0
`
	bin := filepath.Join(dir, "go")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestWriteOverlayWritesFiles(t *testing.T) {
	fakeGoBin(t)
	dir := t.TempDir()
	writeGoMod(t, dir, map[string]string{
		"github.com/sparkwing-dev/sparks-core": "v0.9.0",
	})
	goModBefore, _ := os.ReadFile(filepath.Join(dir, "go.mod"))

	changed, err := writeOverlay(context.Background(), dir, map[string]string{
		"github.com/sparkwing-dev/sparks-core": "v0.10.3",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !changed {
		t.Fatal("expected changed == true")
	}
	overlay, err := os.ReadFile(filepath.Join(dir, OverlayModfileName))
	if err != nil {
		t.Fatalf("overlay missing: %v", err)
	}
	if !strings.Contains(string(overlay), "sparks-core v0.10.3") {
		t.Fatalf("overlay did not contain resolved version:\n%s", overlay)
	}
	if _, err := os.Stat(filepath.Join(dir, overlaySumfileName)); err != nil {
		t.Fatalf("sum missing: %v", err)
	}
	goModAfter, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	if string(goModBefore) != string(goModAfter) {
		t.Fatal("go.mod was modified; hard rule violation")
	}
}

func TestWriteOverlayFastPath(t *testing.T) {
	fakeGoBin(t)
	dir := t.TempDir()
	writeGoMod(t, dir, map[string]string{
		"github.com/sparkwing-dev/sparks-core": "v0.9.0",
	})
	resolved := map[string]string{
		"github.com/sparkwing-dev/sparks-core": "v0.10.3",
	}
	if _, err := writeOverlay(context.Background(), dir, resolved); err != nil {
		t.Fatalf("first write: %v", err)
	}
	changed, err := writeOverlay(context.Background(), dir, resolved)
	if err != nil {
		t.Fatalf("second write: %v", err)
	}
	if changed {
		t.Fatal("expected changed == false on second call")
	}
}

func TestWriteOverlayAppendsMissingRequire(t *testing.T) {
	fakeGoBin(t)
	dir := t.TempDir()
	writeGoMod(t, dir, nil)
	_, err := writeOverlay(context.Background(), dir, map[string]string{
		"github.com/sparkwing-dev/sparks-core": "v0.10.3",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	overlay, _ := os.ReadFile(filepath.Join(dir, OverlayModfileName))
	if !strings.Contains(string(overlay), "sparks-core v0.10.3") {
		t.Fatalf("overlay missing appended require:\n%s", overlay)
	}
}

func TestResolveAndWriteNoManifest(t *testing.T) {
	dir := t.TempDir()
	writeGoMod(t, dir, nil)
	changed, err := ResolveAndWrite(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if changed {
		t.Fatal("expected changed == false when no manifest")
	}
	if _, err := os.Stat(filepath.Join(dir, OverlayModfileName)); !os.IsNotExist(err) {
		t.Fatal("overlay should not exist when there is no manifest")
	}
}

func TestResolveAndWriteUpdatesStaleOverlay(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	fakeGoBin(t)
	dir := t.TempDir()
	writeGoMod(t, dir, map[string]string{
		"github.com/sparkwing-dev/sparks-core": "v0.9.0",
	})
	m1 := &Manifest{Libraries: []Library{
		{Name: "sparks-core", Source: "github.com/sparkwing-dev/sparks-core", Version: "v0.10.3"},
	}}
	changed, err := ResolveAndWrite(context.Background(), dir, m1)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	if !changed {
		t.Fatal("expected first call to change overlay")
	}

	m2 := &Manifest{Libraries: []Library{
		{Name: "sparks-core", Source: "github.com/sparkwing-dev/sparks-core", Version: "v0.11.0"},
	}}
	changed2, err := ResolveAndWrite(context.Background(), dir, m2)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if !changed2 {
		t.Fatal("expected second call to change overlay (different version)")
	}
	overlay, _ := os.ReadFile(filepath.Join(dir, OverlayModfileName))
	if !strings.Contains(string(overlay), "v0.11.0") {
		t.Fatalf("overlay did not update to v0.11.0:\n%s", overlay)
	}

	changed3, err := ResolveAndWrite(context.Background(), dir, m2)
	if err != nil {
		t.Fatalf("third: %v", err)
	}
	if changed3 {
		t.Fatal("expected third call to be a no-op (fast path)")
	}
}

func TestGitignoreAdds(t *testing.T) {
	fakeGoBin(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sparkwingDir := filepath.Join(root, ".sparkwing")
	if err := os.MkdirAll(sparkwingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeGoMod(t, sparkwingDir, nil)

	if _, err := writeOverlay(context.Background(), sparkwingDir, map[string]string{
		"example.com/m": "v0.1.0",
	}); err != nil {
		t.Fatalf("overlay: %v", err)
	}
	gi, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil {
		t.Fatalf("gitignore missing: %v", err)
	}
	if !strings.Contains(string(gi), ".sparkwing/.resolved.*") {
		t.Fatalf("gitignore missing entry:\n%s", gi)
	}

	if _, err := writeOverlay(context.Background(), sparkwingDir, map[string]string{
		"example.com/m": "v0.1.0",
	}); err != nil {
		t.Fatalf("second overlay: %v", err)
	}
	gi2, _ := os.ReadFile(filepath.Join(root, ".gitignore"))
	if strings.Count(string(gi2), ".sparkwing/.resolved.*") != 1 {
		t.Fatalf("gitignore entry duplicated:\n%s", gi2)
	}
}

func TestGitignoreStaysInsideTheProjectWhenAnAncestorHoldsAGitDir(t *testing.T) {
	fakeGoBin(t)
	ancestor := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ancestor, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sparkwingDir := filepath.Join(ancestor, "project", ".sparkwing")
	if err := os.MkdirAll(sparkwingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeGoMod(t, sparkwingDir, nil)

	if _, err := writeOverlay(context.Background(), sparkwingDir, map[string]string{
		"example.com/m": "v0.1.0",
	}); err != nil {
		t.Fatalf("overlay: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ancestor, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("overlay wrote a .gitignore above the project: %v", err)
	}
	gi, err := os.ReadFile(filepath.Join(sparkwingDir, ".gitignore"))
	if err != nil {
		t.Fatalf("gitignore missing: %v", err)
	}
	for _, want := range []string{OverlayModfileName, overlaySumfileName} {
		if !gitignoreContains(string(gi), want) {
			t.Fatalf("gitignore missing %s:\n%s", want, gi)
		}
	}
}

func TestWriteOverlayRejectsEmptyDir(t *testing.T) {
	if _, err := writeOverlay(context.Background(), "", nil); err == nil {
		t.Fatal("expected error for empty dir")
	}
}

func TestOverlayListsMissingRequirementsInOneOrder(t *testing.T) {
	resolved := map[string]string{}
	var want []string
	for i := range 20 {
		name := fmt.Sprintf("example.com/lib%02d", i)
		resolved[name] = "v0.1.0"
		want = append(want, name)
	}
	overlay, err := buildOverlay([]byte("module example.com/consumer\n\ngo 1.25\n"), "go.mod", resolved)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, field := range strings.Fields(string(overlay)) {
		if strings.HasPrefix(field, "example.com/") && field != "example.com/consumer" {
			got = append(got, field)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("requirements = %v, want %v on every run", got, want)
	}
}

func TestGitignoreNamesTheOverlayWithForwardSlashes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, lines := overlayIgnore(filepath.Join(root, "pipelines"))
	if want := []string{"pipelines/" + OverlayModfileName, "pipelines/" + overlaySumfileName}; !slices.Equal(lines, want) {
		t.Fatalf("ignore lines = %q, want %q", lines, want)
	}
}
