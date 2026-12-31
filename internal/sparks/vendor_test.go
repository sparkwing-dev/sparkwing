package sparks

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/mod/module"
	modzip "golang.org/x/mod/zip"

	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
)

func TestCopyModuleTree_ExcludesVendorAndCopiesRest(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "go.mod"), "module example.com/m\n\ngo 1.26.0\n")
	writeFile(t, filepath.Join(src, "hello.go"), "package m\n")
	writeFile(t, filepath.Join(src, "spark.json"), `{"name":"m"}`)
	writeFile(t, filepath.Join(src, "sub", "nested.go"), "package sub\n")
	writeFile(t, filepath.Join(src, "vendor", "dep", "d.go"), "package dep\n")

	dst := filepath.Join(t.TempDir(), "out")
	if err := copyModuleTree(src, dst); err != nil {
		t.Fatalf("copyModuleTree: %v", err)
	}

	for _, rel := range []string{"go.mod", "hello.go", "spark.json", filepath.Join("sub", "nested.go")} {
		if _, err := os.Stat(filepath.Join(dst, rel)); err != nil {
			t.Errorf("expected %s copied: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "vendor")); !os.IsNotExist(err) {
		t.Errorf("expected vendor/ excluded, stat err = %v", err)
	}
}

func TestMakeTreeWritable_AddsWriteBit(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "ro.go")
	writeFile(t, f, "package m\n")
	if err := os.Chmod(f, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := makeTreeWritable(root); err != nil {
		t.Fatalf("makeTreeWritable: %v", err)
	}
	info, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o200 == 0 {
		t.Errorf("expected write bit set, got mode %v", info.Mode())
	}
}

func TestAddReplaceDirective_PreservesRequires(t *testing.T) {
	dir := t.TempDir()
	goMod := filepath.Join(dir, "go.mod")
	original := "module consumer\n\ngo 1.26.0\n\nrequire example.com/dep v1.2.3\n"
	writeFile(t, goMod, original)

	if err := addReplaceDirective(t.Context(), lockProject(t, dir), "example.com/dep", "./sparks/dep"); err != nil {
		t.Fatalf("addReplaceDirective: %v", err)
	}
	got, err := os.ReadFile(goMod)
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	if !strings.Contains(s, "require example.com/dep v1.2.3") {
		t.Errorf("require line lost:\n%s", s)
	}
	if !strings.Contains(s, "replace example.com/dep => ./sparks/dep") {
		t.Errorf("replace directive missing:\n%s", s)
	}
}

func TestVendor_RefusesExistingDest(t *testing.T) {
	sparkwingDir := t.TempDir()
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"), "module consumer\n\ngo 1.26.0\n")
	writeFile(t, filepath.Join(sparkwingDir, vendoredDirName, "templates", "keep.go"), "package templates\n")

	_, err := Vendor(context.Background(), sparkwingDir, "github.com/sparkwing-dev/sparks-core/templates")
	if err == nil {
		t.Fatal("expected refusal when destination already exists")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Errorf("expected 'already exists' error, got %v", err)
	}
}

func TestVendorStopsAtAnUnreadableRequirement(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module consumer.example\nrequire (\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := Vendor(t.Context(), dir, "example.com/dep"); err == nil || !strings.Contains(err.Error(), "parse "+filepath.Join(dir, "go.mod")) {
		t.Errorf("Vendor = %v, want the go.mod parse error rather than a download of the latest version", err)
	}
}

func TestVendorNamesACopyAfterItsModuleAndMajorVersion(t *testing.T) {
	testenv.Tool(t, "go")
	modules := []struct{ path, version, want string }{
		{"example.com/alpha", "v1.0.0", "./sparks/alpha"},
		{"example.com/alpha/v2", "v2.1.0", "./sparks/alpha-v2"},
		{"example.com/beta/v2", "v2.1.0", "./sparks/beta-v2"},
		{"gopkg.in/gamma.v3", "v3.0.0", "./sparks/gamma.v3"},
	}
	var proxies []string
	for _, m := range modules {
		proxy := filepath.ToSlash(buildFileProxy(t, m.path, m.version))
		proxies = append(proxies, (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(proxy, "/")}).String())
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", strings.Join(proxies, ","))
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", writableTempDir(t))
	t.Setenv("GOTOOLCHAIN", "local")
	sparkwingDir := t.TempDir()
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"), "module consumer.example\n\ngo 1.26.0\n")
	writeFile(t, filepath.Join(sparkwingDir, "use.go"), "package consumer\n")

	for _, m := range modules {
		result, err := Vendor(t.Context(), sparkwingDir, m.path)
		if err != nil {
			t.Fatalf("Vendor(%s) = %v", m.path, err)
		}
		if result.RelReplace != m.want {
			t.Errorf("Vendor(%s) copied to %s, want %s", m.path, result.RelReplace, m.want)
		}
	}
}

func TestVendor_EndToEnd(t *testing.T) {
	testenv.Tool(t, "go")
	const modPath = "example.com/fixturemod"
	const modVer = "v0.1.0"

	proxyDir := buildFileProxy(t, modPath, modVer)
	modCache := writableTempDir(t)

	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(proxyDir), "/")}).String())
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", modCache)
	t.Setenv("GOTOOLCHAIN", "local")

	sparkwingDir := t.TempDir()
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"),
		"module consumer.example\n\ngo 1.26.0\n\nrequire "+modPath+" "+modVer+"\n")
	writeFile(t, filepath.Join(sparkwingDir, "use.go"),
		"package consumer\n\nimport _ \""+modPath+"\"\n")

	res, err := Vendor(context.Background(), sparkwingDir, modPath)
	if err != nil {
		t.Fatalf("Vendor: %v", err)
	}
	if res.Version != modVer {
		t.Errorf("resolved version = %q, want %q", res.Version, modVer)
	}

	hello := filepath.Join(sparkwingDir, vendoredDirName, "fixturemod", "hello.go")
	info, err := os.Stat(hello)
	if err != nil {
		t.Fatalf("expected vendored source at %s: %v", hello, err)
	}
	if info.Mode()&0o200 == 0 {
		t.Errorf("vendored file should be writable, got %v", info.Mode())
	}

	goMod, err := os.ReadFile(filepath.Join(sparkwingDir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(goMod), "replace "+modPath+" => ./sparks/fixturemod") {
		t.Errorf("replace directive missing from go.mod:\n%s", goMod)
	}
}

func TestConcurrentVendorKeepsEveryReplace(t *testing.T) {
	// safety: each writer is this test binary run again, so only a lock between processes excludes them.
	if modPath := os.Getenv("SPARKS_TEST_VENDOR"); modPath != "" {
		if _, err := Vendor(t.Context(), os.Getenv("SPARKS_TEST_VENDOR_DIR"), modPath); err != nil {
			t.Fatalf("Vendor %s: %v", modPath, err)
		}
		return
	}
	testenv.Tool(t, "go")
	// safety: each writer downloads between reading go.mod and writing it, so a few already overlap.
	const writers = 6
	modules := make([]string, writers)
	proxies := make([]string, writers)
	for i := range modules {
		modules[i] = fmt.Sprintf("example.com/lib%d", i)
		proxy := filepath.ToSlash(buildFileProxy(t, modules[i], "v0.1.0"))
		proxies[i] = (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(proxy, "/")}).String()
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", strings.Join(proxies, ","))
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", writableTempDir(t))
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("GOTOOLCHAIN", "local")

	sparkwingDir := filepath.Join(t.TempDir(), ".sparkwing")
	writeFile(t, filepath.Join(sparkwingDir, "go.mod"), "module consumer.example\n\ngo 1.26.0\n")
	writeFile(t, filepath.Join(sparkwingDir, "use.go"), "package consumer\n")

	commands := make([]*exec.Cmd, writers)
	outputs := make([]bytes.Buffer, writers)
	for i, modPath := range modules {
		home := t.TempDir()
		commands[i] = exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConcurrentVendorKeepsEveryReplace$")
		commands[i].Env = append(os.Environ(), "SPARKS_TEST_VENDOR="+modPath, "SPARKS_TEST_VENDOR_DIR="+sparkwingDir,
			"HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "config"))
		commands[i].Stdout, commands[i].Stderr = &outputs[i], &outputs[i]
		if err := commands[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	for i, command := range commands {
		if err := command.Wait(); err != nil {
			t.Errorf("vendor %s: %v\n%s", modules[i], err, outputs[i].String())
		}
	}

	goMod, err := os.ReadFile(filepath.Join(sparkwingDir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, modPath := range modules {
		if want := modPath + " => ./sparks/" + path.Base(modPath); !strings.Contains(string(goMod), want) {
			t.Errorf("go.mod lacks %q:\n%s", want, goMod)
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

func buildFileProxy(t *testing.T, modPath, version string) string {
	t.Helper()
	proxyRoot := t.TempDir()

	src := t.TempDir()
	writeFile(t, filepath.Join(src, "go.mod"), "module "+modPath+"\n\ngo 1.26.0\n")
	writeFile(t, filepath.Join(src, "hello.go"), "package fixturemod\n\n// Hello is a fixture symbol.\nfunc Hello() string { return \"hi\" }\n")
	writeFile(t, filepath.Join(src, "spark.json"), `{"name":"fixturemod","description":"fixture","author":"test","packages":[{"path":".","description":"root"}]}`)

	escaped, err := module.EscapePath(modPath)
	if err != nil {
		t.Fatal(err)
	}
	vdir := filepath.Join(proxyRoot, filepath.FromSlash(escaped), "@v")
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(vdir, "list"), version+"\n")
	writeFile(t, filepath.Join(vdir, version+".info"), `{"Version":"`+version+`","Time":"2024-01-01T00:00:00Z"}`)
	goModBytes, err := os.ReadFile(filepath.Join(src, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(vdir, version+".mod"), string(goModBytes))

	var buf bytes.Buffer
	if err := modzip.CreateFromDir(&buf, module.Version{Path: modPath, Version: version}, src); err != nil {
		t.Fatalf("CreateFromDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(vdir, version+".zip"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return proxyRoot
}

func writableTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sparks-modcache")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
			if werr == nil {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
		_ = os.RemoveAll(dir)
	})
	return dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadModuleReportsWhatGoPrinted(t *testing.T) {
	testenv.Tool(t, "go")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "")

	_, _, err := DownloadModule(t.Context(), dir, "example.com/lib", "latest")

	if err == nil || !strings.Contains(err.Error(), "missing module declaration") {
		t.Errorf("DownloadModule = %v, want go's reason", err)
	}
}

func TestDownloadModuleReportsAFailedCommandThatPrintedJSON(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the go stand-in is a POSIX script")
	}
	for name, printed := range map[string]string{"partial": `{"Path":`, "complete": `{"Dir":"/cache/lib","Version":"v1.0.0"}`} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nprintf '%s' '"+printed+"'\necho 'disk is full' >&2\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			_, _, err := DownloadModule(t.Context(), t.TempDir(), "example.com/lib", "v1.0.0")
			if err == nil || !strings.Contains(err.Error(), "example.com/lib@v1.0.0") || !strings.Contains(err.Error(), "disk is full") {
				t.Fatalf("DownloadModule = %v, want the command's failure", err)
			}
		})
	}
}

func TestInstallVendoredNamesTheModuleItCouldNotCopy(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module consumer\n")
	err := installVendored(t.Context(), lockProject(t, dir), "example.com/lib", filepath.Join(dir, "gone"), filepath.Join(dir, "sparks", "lib"), "./sparks/lib")
	if err == nil || !strings.HasPrefix(err.Error(), "sparks: copy example.com/lib to ") {
		t.Fatalf("installVendored = %v, want the module and the operation", err)
	}
}
