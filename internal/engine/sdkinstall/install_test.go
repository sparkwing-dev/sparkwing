package sdkinstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestTypeScriptMissingMainNamesManifestRepair(t *testing.T) {
	installNativeToolFixture(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeInput(t, dir, "package.json", []byte(`{"dependencies":{"@sparkwing/sdk":"0.20.0"}}`))
	writeInput(t, dir, "package-lock.json", []byte(`{"lockfileVersion":3,"packages":{"":{"dependencies":{"@sparkwing/sdk":"0.20.0"}},"node_modules/@sparkwing/sdk":{"version":"0.20.0"}}}`))
	request, err := json.Marshal(engine.SDKInstallRequest{Directory: dir, SDK: engineid.TypeScriptSDK})
	if err != nil {
		t.Fatal(err)
	}
	var output, diagnostics bytes.Buffer
	err = Run(t.Context(), bytes.NewReader(request), &output, &diagnostics)
	var refusal *apierr.Error
	if !errors.As(err, &refusal) || refusal.Code != apierr.BadRequest || !strings.Contains(refusal.Message, "package.json") || !strings.Contains(refusal.Hint, `"main": "index.ts"`) || output.Len() != 0 {
		t.Fatalf("missing main did not name the manifest repair: %v, output=%s", err, &output)
	}
	writeInput(t, dir, "package.json", []byte(`{"main":"index.ts","dependencies":{"@sparkwing/sdk":"0.20.0"}}`))
	writeInput(t, dir, "index.ts", []byte("export {}"))
	if err := Run(t.Context(), bytes.NewReader(request), &output, &diagnostics); err != nil {
		t.Fatalf("applying the manifest repair failed: %v", err)
	}
	var installed engine.SDKCommand
	if err := json.Unmarshal(output.Bytes(), &installed); err != nil || len(installed.Command) != 2 || installed.Command[1] != filepath.Join(dir, "index.ts") {
		t.Fatalf("repaired entry is not executable: %+v, %v", installed, err)
	}
}

const nativeInstallFixtureSource = `package main
import("fmt";"os";"path/filepath";"strings")
var Version="dev"
func main(){
 args:=os.Args[1:]
 if strings.Contains(filepath.Base(os.Args[0]),"node") && len(args)>0 && strings.HasSuffix(args[0],"npm-cli.js") { args=args[1:] }
 if strings.Contains(filepath.Base(os.Args[0]),"npm") || strings.Contains(filepath.Base(os.Args[0]),"node") {
  if len(args)==5 && args[0]=="ci" && args[1]=="--dry-run" && args[2]=="--ignore-scripts" && args[3]=="--no-audit" && args[4]=="--no-fund" { return }
  if len(args)!=4 || args[0]!="install" || args[1]!="--no-save" || args[2]!="--no-audit" || args[3]!="--no-fund" { os.Exit(10) }
  dir:=filepath.Join("node_modules","@sparkwing","sdk")
  if os.MkdirAll(dir,0700)!=nil || os.WriteFile(filepath.Join(dir,"package.json"),[]byte("{\"version\":\"0.20.0\"}"),0600)!=nil { os.Exit(11) }
  return
 }
 if len(os.Args)>1 && os.Args[1]=="env" { if len(os.Args)>2 && os.Args[2]=="-json" { fmt.Print("{\"GOVERSION\":\"go1.26.9\"}") } else { fmt.Print("auto\ngo1.26.9\noff\n") };return }
 if len(os.Args)>1 && os.Args[1]=="mod" { return }
 if len(os.Args)>1 && os.Args[1]=="list" { fmt.Print("{\"Path\":\"github.com/sparkwing-dev/sparkwing/sparkwing\",\"Version\":\"v0.20.0\"}");return }
 for i,arg:=range os.Args { if arg=="-o" && i+1<len(os.Args) { if os.WriteFile(os.Args[i+1],[]byte("locally-built-fixture"),0700)!=nil { os.Exit(12) };fmt.Fprintln(os.Stderr,os.Getenv("HTTPS_PROXY"));return } }
 os.Exit(13)
}`

func TestRunSDKInstallBuildsLocallyAndUsesNativeLockfile(t *testing.T) {
	installNativeToolFixture(t)
	secret := "proxy-secret-native-installer"
	t.Setenv("HTTPS_PROXY", "http://user:"+secret+"@proxy.example")
	for _, sdk := range []engineid.SDKKind{engineid.GoSDK, engineid.TypeScriptSDK} {
		t.Run(string(sdk), func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if sdk == engineid.GoSDK {
				writeInput(t, dir, "go.mod", []byte("module fixture\ngo 1.26\nrequire "+engine.GoModule+" v0.20.0\n"))
			} else {
				writeInput(t, dir, "package-lock.json", []byte(`{"lockfileVersion":3,"packages":{"":{"dependencies":{"@sparkwing/sdk":"0.20.0"}},"node_modules/@sparkwing/sdk":{"version":"0.20.0"}}}`))
			}
			if sdk == engineid.TypeScriptSDK {
				writeInput(t, dir, "package.json", []byte(`{"main":"main.ts","dependencies":{"@sparkwing/sdk":"0.20.0"}}`))
				writeInput(t, dir, "main.ts", []byte("export {}"))
			} else {
				writeInput(t, dir, "main.go", []byte("package main\nfunc main(){}"))
			}
			body, err := json.Marshal(engine.SDKInstallRequest{Directory: dir, SDK: sdk, ExecutableDirectory: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if err := Run(t.Context(), bytes.NewReader(body), &stdout, &stderr); err != nil {
				t.Fatal(err)
			}
			var command engine.SDKCommand
			if err := json.Unmarshal(stdout.Bytes(), &command); err != nil {
				t.Fatal(err)
			}
			if command.Directory != dir || len(command.Command) == 0 || !filepath.IsAbs(command.Command[0]) || strings.Contains(stderr.String(), secret) {
				t.Fatalf("command=%+v stderr=%s", command, stderr.String())
			}
			if sdk == engineid.TypeScriptSDK {
				if len(command.Command) != 2 || command.Command[1] != filepath.Join(dir, "main.ts") {
					t.Fatalf("TypeScript retained a preload: %+v", command)
				}
			} else {
				first := command.Command[0]
				stdout.Reset()
				request := engine.SDKInstallRequest{Directory: dir, SDK: sdk, ExecutableDirectory: t.TempDir()}
				body, err = json.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				if err := Run(t.Context(), bytes.NewReader(body), &stdout, &stderr); err != nil {
					t.Fatalf("local binary cache: %v", err)
				}
				if err := json.Unmarshal(stdout.Bytes(), &command); err != nil || first == command.Command[0] {
					t.Fatalf("owned command did not change: %+v, %v", command, err)
				}
			}
			for _, input := range [][]byte{[]byte(`{"directory":"a","directory":"b"}`), []byte(`{"directory":"a","Directory":"b","sdk":"go"}`), []byte(`{"sdk":"go","SDK":"typescript"}`), []byte(`{"environment":["TOKEN=credential"]}`), append(bytes.Clone(body), []byte(" {}")...)} {
				stdout.Reset()
				if err := Run(t.Context(), bytes.NewReader(input), &stdout, &stderr); err == nil || stdout.Len() != 0 {
					t.Fatalf("invalid installation returned a command: %v", err)
				}
			}
		})
	}
}

func installNativeToolFixture(t testing.TB) (string, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("SPARKWING_HOME", root)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	source := filepath.Join(root, "tool.go")
	if err := os.WriteFile(source, []byte(nativeInstallFixtureSource), 0o600); err != nil {
		t.Fatal(err)
	}
	toolPath := filepath.Join(root, "tool.exe")
	build := exec.Command("go", "build", "-p", "2", "-o", toolPath, source)
	if body, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build native tool fixture: %s %v", body, err)
	}
	tool, err := os.ReadFile(toolPath)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	for _, name := range []string{"go", "npm", "node"} {
		if runtime.GOOS == "windows" && name == "npm" {
			writeInput(t, bin, "npm.cmd", []byte("@exit /b 99\r\n"))
			continue
		}
		if err := os.WriteFile(filepath.Join(bin, name+suffix), tool, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	return bin, suffix
}

func writeInput(t testing.TB, dir, name string, body []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
		t.Fatal(err)
	}
}
