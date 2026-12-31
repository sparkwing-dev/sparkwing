package main

import (
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/testshell"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

func isolateUpdateTests(t *testing.T) {
	t.Helper()
	fetch, release, revision, installed, download, api := updateFetchLatest, updateLookupRelease, updateLookupRevision, updateReadInstalled, updateDownloadInstall, updateReleaseAPI
	invoking, destination := updateReadInvoking, updateDestination
	sdkVersion := updateSDKVersion
	t.Cleanup(func() {
		updateFetchLatest = fetch
		updateLookupRelease = release
		updateLookupRevision = revision
		updateReadInstalled = installed
		updateDownloadInstall = download
		updateReleaseAPI = api
		updateReadInvoking = invoking
		updateDestination = destination
		updateSDKVersion = sdkVersion
	})
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "installed"), []byte("fixture before"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("SPARKWING_HOME", filepath.Join(home, "state"))
	updateFetchLatest = func(context.Context) (string, error) { return "v0.49.0", nil }
	updateSDKVersion = func(_ context.Context, requested string) (string, error) {
		if requested != "" {
			return requested, nil
		}
		return "v0.49.0", nil
	}
	updateLookupRelease = lookupUpdateRelease
	updateLookupRevision = lookupUpdateRevision
	updateReadInvoking = func() updateIdentity { return updateReadInstalled() }
	updateDownloadInstall = func(string, string) (installedRelease, error) {
		t.Error("check attempted an install")
		return installedRelease{}, errors.New("unexpected install")
	}
}

func runUpdateArtifactFixture(t *testing.T, args []string) error {
	t.Helper()
	calls := []string{}
	command := updateCommand{
		out: os.Stdout, install: updateBinary,
		check: func(version string, force, override bool) updateCheckReport {
			return gatherUpdateCheck("cli", version, force, override)
		},
		units: func(context.Context) (wingd.ManagedUnitManager, error) { return updateUnitsFixture{calls: &calls}, nil },
	}
	return command.runArgs(t.Context(), args)
}

func updateMetadataFixture(t *testing.T) (*atomic.Int32, string) {
	t.Helper()
	var requests atomic.Int32
	revision := strings.Repeat("a", 40)
	updateLookupRelease = func(_ context.Context, version string) error {
		requests.Add(1)
		if version == "v9.99.99" {
			return errors.New("release not found")
		}
		return nil
	}
	updateLookupRevision = func(context.Context, string) (string, error) {
		requests.Add(1)
		return revision, nil
	}
	return &requests, revision
}

func checkUpdate(t *testing.T, args ...string) (updateCheckReport, int) {
	t.Helper()
	var commandError error
	out := captureStdout(t, func() { commandError = runSparkwing(append([]string{"update"}, args...)) })
	var report updateCheckReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("update check output is not one JSON record: %v %q (%v)", err, out, commandError)
	}
	if report.Kind != "update_check" || report.Tool != "sparkwing" || report.Strategy != "release" {
		t.Fatalf("shared update contract: %+v", report)
	}
	return report, exitCodeFor(commandError)
}

func readPinSummary(dir string) *InfoSDKPin {
	return gatherSDKPinWith(Info{Project: InfoProject{Found: true, SparkwingDir: dir}}, engineid.GoSDK, engine.ReadPin, func(pin engineid.Pin) (string, error) {
		if pin.Replacement != "" {
			return "(devel)", nil
		}
		return "v0.80.0", nil
	})
}

func TestUnifiedUpdateCheckReleaseStatesAndProvenance(t *testing.T) {
	isolateUpdateTests(t)
	_, revision := updateMetadataFixture(t)
	clean, dirty := false, true
	for _, tc := range []struct {
		name, current, target string
		dirty                 *bool
		revision, status      string
		code                  int
	}{
		{"current", "v0.49.0", "", &clean, revision, "current", 0},
		{"release commit pseudo-version", "v0.0.0-20260916172407-926a5e82d62d", "", &clean, revision, "current", 0},
		{"behind", "v0.48.0", "", &clean, revision, "update_available", 1},
		{"ahead", "v0.50.0", "", &clean, revision, "ahead", 0},
		{"explicit target", "v0.49.0", "v0.50.0", &clean, revision, "update_available", 1},
		{"missing requested release", "v0.49.0", "v9.99.99", &clean, revision, "unknown", 2},
		{"dirty same label", "v0.49.0", "", &dirty, revision, "unknown", 2},
		{"different commit same label", "v0.49.0", "", &clean, strings.Repeat("b", 40), "unknown", 2},
		{"different commit older label", "v0.48.0", "", &clean, strings.Repeat("b", 40), "unknown", 2},
		{"missing provenance", "v0.49.0", "", nil, "", "unknown", 2},
		{"development", "v0.49.0-dev+abcdef12", "", &clean, revision, "unknown", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updateReadInstalled = func() updateIdentity {
				return updateIdentity{Version: tc.current, Revision: tc.revision, Dirty: tc.dirty}
			}
			args := []string{"--dry-run"}
			if tc.target != "" {
				args = append(args, "--version", tc.target)
			}
			report, code := checkUpdate(t, args...)
			if report.Target != "cli" || report.Status != tc.status || code != tc.code {
				t.Fatalf("got %+v exit%d", report, code)
			}
		})
	}
	for _, path := range []string{os.Getenv("SPARKWING_HOME"), os.Getenv("XDG_CONFIG_HOME")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("check wrote %s", path)
		}
	}
}

func TestUnifiedUpdateRejectsInputsBeforeProbes(t *testing.T) {
	isolateUpdateTests(t)
	called := false
	updateFetchLatest = func(context.Context) (string, error) { called = true; return "v0.49.0", nil }
	updateReadInstalled = func() updateIdentity { called = true; return updateIdentity{} }
	updateLookupRelease = func(context.Context, string) error { called = true; return nil }
	for _, refusal := range []struct {
		args []string
		says string
	}{
		{[]string{"--cli=false"}, "unknown flag --cli;"},
		{[]string{"--sdk"}, "unknown flag --sdk;"},
		{[]string{"--check"}, "unknown flag --check;"},
		{[]string{"--version", "../../not-a-tag"}, "--version must be a canonical release tag"},
		{[]string{"--version="}, "--version requires TAG"},
		{[]string{"--dry-run", "-o", "jsonl"}, "--output requires one of pretty, json, plain"},
		{[]string{"--output="}, "--output requires FORMAT"},
		{[]string{"extra"}, "unexpected positional argument"},
	} {
		err := runSparkwing(append([]string{"update"}, refusal.args...))
		if err == nil || exitCodeFor(err) != int(clisurface.ExitUsage) || !strings.Contains(err.Error(), refusal.says) {
			t.Errorf("update %v answered %v (exit %d), want a usage refusal saying %q", refusal.args, err, exitCodeFor(err), refusal.says)
		}
	}
	if called {
		t.Fatal("invalid input performed a probe")
	}
	for _, path := range []string{os.Getenv("SPARKWING_HOME"), os.Getenv("XDG_CONFIG_HOME")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("invalid args wrote %s", path)
		}
	}
}

func TestUnifiedUpdateCheckPreservesHoldAndOutputModes(t *testing.T) {
	isolateUpdateTests(t)
	_, revision := updateMetadataFixture(t)
	clean := false
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{Version: "v0.48.0", Revision: revision, Dirty: &clean, Path: filepath.Join(os.Getenv("HOME"), "installed")}
	}
	writeVersionHold(t, "v0.48")
	report, code := checkUpdate(t, "--dry-run")
	if code != 1 || report.BlockedReason == "" {
		t.Fatalf("hold not reported: %+v %d", report, code)
	}
	if hold := resolveVersionHold(); hold.Value != "v0.48" {
		t.Fatalf("check changed hold: %+v", hold)
	}
	for _, mode := range []string{"plain", "pretty"} {
		var err error
		out := captureStdout(t, func() { err = runUpdateArgs([]string{"--dry-run", "-o", mode}) })
		if exitCodeFor(err) != 1 {
			t.Fatalf("mode %s exit: %v", mode, err)
		}
		if mode == "plain" && out != "update_available\n" {
			t.Fatalf("plain output: %q", out)
		}
		if mode == "pretty" && (!strings.Contains(out, "installed:") || !strings.Contains(out, "blocked:")) {
			t.Fatalf("pretty output: %q", out)
		}
	}
}

func TestUnifiedSameLabelLocalBuildStillReportsOperatorHold(t *testing.T) {
	isolateUpdateTests(t)
	updateMetadataFixture(t)
	clean := false
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{Version: "v0.49.0", Revision: strings.Repeat("b", 40), Dirty: &clean, Path: filepath.Join(os.Getenv("HOME"), "installed")}
	}
	writeVersionHold(t, "v0.48")
	report, code := checkUpdate(t, "--dry-run", "--version", "v0.49.0")
	if code != 2 || report.Status != "unknown" || !strings.Contains(report.BlockedReason, "operator CLI version hold") {
		t.Fatalf("same-label local build hid hold: %+v %d", report, code)
	}
	if _, err := updateBinary("v0.49.0", false, false); err == nil || !strings.Contains(err.Error(), "operator set a version hold") {
		t.Fatalf("actual local replacement ignored hold: %v", err)
	}
}

func TestUnifiedUpdateRefusesUnreadableHoldEvenForCurrentVersion(t *testing.T) {
	isolateUpdateTests(t)
	_, revision := updateMetadataFixture(t)
	clean := false
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{Version: "v0.49.0", Revision: revision, Dirty: &clean, Path: filepath.Join(os.Getenv("HOME"), "installed")}
	}
	path, err := versionHoldPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	report, code := checkUpdate(t, "--dry-run")
	if code != 2 || report.BlockedReason == "" || report.Status != "unknown" {
		t.Fatalf("unsafe hold bypassed: %+v %d", report, code)
	}
	if _, err := updateBinary("v0.49.0", false, true); err == nil {
		t.Fatal("unsafe hold bypassed during actual update")
	}
	if hold := gatherVersionReport(true).Hold; hold == nil || hold.Error == "" {
		t.Fatal("version card hid hold read error")
	}
}

func sdkUpdateFixture(t *testing.T, extra string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".sparkwing")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main(){}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	module := "module fixture\n\ngo 1.26.0\n\nrequire " + sdkModulePath + " v0.48.0\n" + extra
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(module), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	return dir
}

func TestUnifiedSDKCheckReadsPinWithoutGoOrModuleWrites(t *testing.T) {
	isolateUpdateTests(t)
	updateMetadataFixture(t)
	dir := sdkUpdateFixture(t, "")
	before, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	spy := filepath.Join(t.TempDir(), "go-called")
	bin := t.TempDir()
	testshell.Install(t, filepath.Join(bin, "go"), "#!/bin/sh\nprintf called > "+shellSingleQuote(filepath.ToSlash(spy))+"\nexit 99\n")
	t.Setenv("PATH", bin)
	report := readPinSummary(dir)
	if report.Pin != "v0.48.0" || report.Runs != "v0.80.0" || report.Refusal != "" {
		t.Fatalf("SDK summary: %+v", report)
	}
	after, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil || string(after) != string(before) {
		t.Fatal("SDK check changed go.mod")
	}
	if _, err := os.Stat(spy); !os.IsNotExist(err) {
		t.Fatal("SDK check invoked Go")
	}
	if _, err := os.Stat(filepath.Join(dir, "go.sum")); !os.IsNotExist(err) {
		t.Fatal("SDK check wrote go.sum")
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), append(before, []byte("replace "+sdkModulePath+" => ../local-sdk\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	report = readPinSummary(dir)
	if report.Runs != "(devel)" || report.Refusal != "" {
		t.Fatalf("replacement misreported: %+v", report)
	}
}

func TestUnifiedUpdateReceiptUsesInstalledArtifactAndReinstallsLocalSameLabel(t *testing.T) {
	isolateUpdateTests(t)
	_, revision := updateMetadataFixture(t)
	clean := false
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{Version: "v0.49.0", Revision: strings.Repeat("b", 40), Dirty: &clean, Path: filepath.Join(os.Getenv("HOME"), "installed")}
	}
	path := filepath.Join(t.TempDir(), "installed-candidate")
	called := false
	updateDownloadInstall = func(version, _ string) (installedRelease, error) {
		called = true
		if err := os.WriteFile(path, []byte("verified fixture"), 0o700); err != nil {
			return installedRelease{}, err
		}
		return installedRelease{path: path, version: version, digest: "fixture-sha256"}, nil
	}
	var commandError error
	out := captureStdout(t, func() { commandError = runUpdateArtifactFixture(t, []string{"--version", "v0.49.0"}) })
	if commandError == nil || out != "" || !called {
		t.Fatalf("unconfirmed identity: err=%v output=%q installed=%t", commandError, out, called)
	}
	var result updateReceipt
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{Version: "v0.49.0", Revision: revision, Dirty: &clean, Path: filepath.Join(os.Getenv("HOME"), "installed")}
	}
	called = false
	out = captureStdout(t, func() { commandError = runUpdateArtifactFixture(t, []string{"--version", "v0.49.0"}) })
	if commandError != nil {
		t.Fatal(commandError)
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if called || result.Status != "current" {
		t.Fatal("verified current release was reinstalled")
	}
}

func TestVersionUpdateIsAbsentFromDispatchAndRegistry(t *testing.T) {
	isolateUpdateTests(t)
	for _, command := range allCommands {
		if command.Path == "sparkwing version update" {
			t.Fatal("retired update command remains registered")
		}
	}
	for _, args := range [][]string{{"update"}, {"update", "--help"}, {"-o", "json", "update", "--help"}, {"--help", "update"}} {
		if err := runVersionArgs(args); err == nil {
			t.Fatalf("retired version update was accepted: %v", args)
		}
	}
}

func TestUpdateMetadataSharesOneDeadlineAcrossLookups(t *testing.T) {
	isolateUpdateTests(t)
	clean := false
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{Version: "v0.49.0", Revision: strings.Repeat("a", 40), Dirty: &clean, Path: filepath.Join(os.Getenv("HOME"), "installed")}
	}
	var deadline time.Time
	updateFetchLatest = func(ctx context.Context) (string, error) {
		var ok bool
		deadline, ok = ctx.Deadline()
		if !ok {
			t.Fatal("latest lookup has no deadline")
		}
		return "v0.49.0", nil
	}
	updateLookupRelease = func(ctx context.Context, _ string) error {
		if got, _ := ctx.Deadline(); got != deadline {
			t.Fatal("release lookup reset budget")
		}
		return nil
	}
	updateLookupRevision = func(ctx context.Context, _ string) (string, error) {
		if got, _ := ctx.Deadline(); got != deadline {
			t.Fatal("tag lookup reset budget")
		}
		return strings.Repeat("a", 40), nil
	}
	report := gatherUpdateCheck("cli", "", false, false)
	if report.Status != "current" {
		t.Fatalf("shared deadline check: %+v", report)
	}
}

func TestInstalledArtifactIdentityReadsMetadataWithoutExecuting(t *testing.T) {
	path, marker := buildUpdateArtifact(t, "v9.8.7")
	identity := installedArtifactIdentity(path)
	if identity.Version != "v9.8.7" || identity.Path != path {
		t.Fatalf("artifact metadata: %+v", identity)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("artifact was executed for metadata")
	}
}

func TestRunUpdateReportsReleaseTagForPseudoVersionArtifact(t *testing.T) {
	isolateUpdateTests(t)
	revision := strings.Repeat("a", 40)
	clean := false
	pseudo := "v0.0.0-20260916172407-926a5e82d62d"
	updateFetchLatest = func(context.Context) (string, error) { return "v0.52.8", nil }
	updateLookupRevision = func(context.Context, string) (string, error) {
		return revision, nil
	}
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{
			Version: pseudo, Revision: strings.Repeat("b", 40), Dirty: &clean,
			Path: filepath.Join(os.Getenv("HOME"), "installed"),
		}
	}
	path := filepath.Join(t.TempDir(), "installed-candidate")
	updateDownloadInstall = func(version, _ string) (installedRelease, error) {
		if err := os.WriteFile(path, []byte("verified release"), 0o700); err != nil {
			return installedRelease{}, err
		}
		return installedRelease{path: path, version: version, digest: strings.Repeat("a", 64)}, nil
	}
	var commandError error
	out := captureStdout(t, func() {
		commandError = runUpdateArtifactFixture(t, nil)
	})
	if commandError != nil {
		t.Fatal(commandError)
	}
	var receipt updateReceipt
	if err := json.Unmarshal([]byte(out), &receipt); err != nil {
		t.Fatalf("update receipt: %v %q", err, out)
	}
	if receipt.Before.Version != pseudo || receipt.After.Version != "v0.52.8" {
		t.Fatalf("update receipt identities = before %q after %q", receipt.Before.Version, receipt.After.Version)
	}
	if receipt.RunnerServices != updateRunnerServicesNote {
		t.Fatalf("updated receipt runner services = %q", receipt.RunnerServices)
	}

	mismatchedPath, _ := buildUpdateArtifact(t, "v9.8.7")
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{
			Version: pseudo, Revision: strings.Repeat("b", 40), Dirty: &clean,
			Path: filepath.Join(os.Getenv("HOME"), "installed"),
		}
	}
	updateDownloadInstall = func(version, _ string) (installedRelease, error) {
		return installedRelease{path: mismatchedPath, version: version, digest: strings.Repeat("a", 64)}, nil
	}
	out = captureStdout(t, func() {
		commandError = runUpdateArtifactFixture(t, nil)
	})
	if commandError == nil || out != "" {
		t.Fatalf("mismatched identity received success: err=%v output=%q", commandError, out)
	}

	updateReadInstalled = func() updateIdentity {
		return updateIdentity{
			Version: pseudo, Revision: revision, Dirty: &clean,
			Path: filepath.Join(os.Getenv("HOME"), "installed"),
		}
	}
	updateDownloadInstall = func(string, string) (installedRelease, error) {
		t.Fatal("current pseudo-version was reinstalled")
		return installedRelease{}, errors.New("unreachable")
	}
	out = captureStdout(t, func() {
		commandError = runUpdateArtifactFixture(t, nil)
	})
	if commandError != nil {
		t.Fatal(commandError)
	}
	receipt = updateReceipt{}
	if err := json.Unmarshal([]byte(out), &receipt); err != nil {
		t.Fatalf("current receipt: %v %q", err, out)
	}
	if receipt.Status != "current" || receipt.After.Version != "v0.52.8" || receipt.RunnerServices != "" {
		t.Fatalf("current receipt = %+v", receipt)
	}
}

func TestReleaseStyleBuildKeepsRuntimeTagDistinctFromGoPseudoVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds a release-style CLI artifact")
	}
	dir := t.TempDir()
	repo, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(repo, "..", ".."))
	goMod := "module fixture\n\ngo 1.26.6\n\nrequire github.com/sparkwing-dev/sparkwing v0.0.0-20260916172407-926a5e82d62d\n\nreplace github.com/sparkwing-dev/sparkwing => " + root + "\nreplace github.com/sparkwing-dev/sparkwing/sparkwing => " + filepath.Join(root, "sparkwing") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o600); err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.sum"), sums, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sparkwing")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w -X main.Version=v0.52.8", "-o", path, "github.com/sparkwing-dev/sparkwing/cmd/sparkwing")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release-style build: %v %s", err, out)
	}
	versionOut, err := exec.Command(path, "version", "-o", "plain", "--offline").Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(versionOut) != "v0.52.8\n" {
		t.Fatalf("runtime version = %q", versionOut)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := buildinfo.Read(f)
	if err != nil || !pseudoVersionRE.MatchString(info.Main.Version) {
		t.Fatalf("Go build metadata = %q, %v; want a pseudo-version", info.Main.Version, err)
	}
}

func buildUpdateArtifact(t *testing.T, version string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "artifact")
	marker := filepath.Join(dir, "executed")
	source := "package main\nimport \"os\"\nvar Version string\nfunc main(){_ = os.WriteFile(" + fmt.Sprintf("%q", marker) + ",[]byte(Version),0600)}\n"
	main := filepath.Join(dir, "main.go")
	if err := os.WriteFile(main, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-trimpath=false", "-ldflags", "-X main.Version="+version, "-o", path, main)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build identity fixture: %v %s", err, out)
	}
	return path, marker
}

func TestUnifiedUpdateUsesDestinationRatherThanInvokingProcess(t *testing.T) {
	path, marker := buildUpdateArtifact(t, "v9.8.7")
	isolateUpdateTests(t)
	updateDestination = func() (string, error) { return path, nil }
	updateReadInstalled = readInstalledUpdateIdentity
	before := Version
	Version = "v0.1.0"
	t.Cleanup(func() { Version = before })
	result, err := updateBinary("v9.7.0", false, false)
	if err == nil || !strings.Contains(err.Error(), "older than the installed v9.8.7") {
		t.Fatalf("downgrade guard used process identity: %+v %v", result, err)
	}
	if result.Before.Version != "v9.8.7" || result.Before.Path != path {
		t.Fatalf("receipt before was not disk identity: %+v", result)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("destination binary was executed")
	}
}

func TestVersionCardComparesInvokingBuildWhenDiskDiffers(t *testing.T) {
	isolateUpdateTests(t)
	_, revision := updateMetadataFixture(t)
	clean := false
	before := Version
	Version = "v0.48.0"
	t.Cleanup(func() { Version = before })
	updateReadInvoking = func() updateIdentity { return updateIdentity{Version: "v0.48.0", Revision: revision, Dirty: &clean} }
	updateReadInstalled = func() updateIdentity { return updateIdentity{Version: "v0.49.0", Revision: revision, Dirty: &clean} }
	card := gatherVersionReport(false)
	check := gatherUpdateCheck("cli", "", false, false)
	if card.CLI.Installed != "v0.48.0" || card.CLIStatus != "update_available" || !card.Behind || check.Status != "current" {
		t.Fatalf("process and disk identities mixed: card=%+v check=%+v", card, check)
	}
}

func TestSDKCheckRefusesOversizedModuleWithoutWriting(t *testing.T) {
	isolateUpdateTests(t)
	dir := sdkUpdateFixture(t, "")
	file := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(file, []byte(strings.Repeat("x", releaseasset.MaxMetadataBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	report := readPinSummary(dir)
	if report.Runs != "" || !strings.Contains(report.Refusal, "1 MiB") {
		t.Fatalf("oversized module misreported: runs=%q refusal=%.200q (%d bytes)", report.Runs, report.Refusal, len(report.Refusal))
	}
	if _, err := os.Stat(os.Getenv("SPARKWING_HOME")); !os.IsNotExist(err) {
		t.Fatal("oversized module check wrote state")
	}
}

func TestVersionCardUsesSharedComparisonWithoutRepeatingLookups(t *testing.T) {
	isolateUpdateTests(t)
	requests, revision := updateMetadataFixture(t)
	clean := false
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{Version: "v0.49.0", Revision: strings.Repeat("b", 40), Dirty: &clean, Path: filepath.Join(os.Getenv("HOME"), "installed")}
	}
	lookups := 0
	updateFetchLatest = func(context.Context) (string, error) { lookups++; return "v0.49.0", nil }
	report := gatherVersionReport(false)
	if report.CLIStatus != "unknown" || report.CLIReason == "" || report.Behind {
		t.Fatalf("version comparison contradicted update check: %+v", report)
	}
	if lookups != 1 || requests.Load() != 2 {
		t.Fatalf("comparison repeated HTTP lookups: latest%d metadata%d", lookups, requests.Load())
	}
	text := captureStdout(t, func() { printVersionTable(report) })
	cli := strings.Split(text, "Project at ")[0]
	if strings.Contains(cli, "up to date") || !strings.Contains(cli, "comparison unknown") {
		t.Fatalf("card falsely claimed current: %s", cli)
	}
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{Version: "v0.49.0", Revision: revision, Dirty: &clean, Path: filepath.Join(os.Getenv("HOME"), "installed")}
	}
	report = gatherVersionReport(false)
	if report.CLIStatus != "current" {
		t.Fatalf("verified release not current: %+v", report)
	}
	lookups = 0
	requests.Store(0)
	report = gatherVersionReport(true)
	if report.CLIStatus != "not_checked" || lookups != 0 || requests.Load() != 0 {
		t.Fatal("offline version performed a lookup")
	}
}

func TestUnifiedSDKUpdateUsesResolvedReleaseAndNativeGoSequence(t *testing.T) {
	isolateUpdateTests(t)
	updateFetchLatest = func(context.Context) (string, error) { t.Fatal("SDK mutation queried engine releases"); return "", nil }
	updateMetadataFixture(t)
	dir := sdkUpdateFixture(t, "")
	bin := t.TempDir()
	log := filepath.Join(bin, "go-argv")
	cwd := "\"$PWD\""
	if runtime.GOOS == "windows" {
		cwd = "\"$(pwd -W)\""
	}
	script := "#!/bin/sh\nif [ \"$1\" = env ]; then printf 'go1.26.6+auto\\ngo1.26.6\\noff\\n'; exit 0; fi\nprintf '%s|%s|%s\\n' " + cwd + " \"$GOTOOLCHAIN\" \"$*\" >> '" + filepath.ToSlash(log) + "'\n" +
		"case \"$1\" in\nget) printf 'module fixture\\n\\ngo 1.26.0\\n\\nrequire " + sdkModulePath + " v0.49.0\\n' > go.mod;;\nmod) printf 'tidy diagnostic\\n'; printf 'fixture sum\\n' > go.sum;;\n*) exit 91;;\nesac\n"
	testshell.Install(t, filepath.Join(bin, "go"), script)
	t.Setenv("PATH", bin)
	t.Setenv("GOTOOLCHAIN", "go1.26.6+auto")
	writeVersionHold(t, "v0.10")
	var commandError error
	out := captureStdout(t, func() { commandError = runReposUpdateArgs([]string{"--in-place"}) })
	if commandError != nil {
		t.Fatal(commandError)
	}
	var receipt updateReceipt
	if err := json.Unmarshal([]byte(out), &receipt); err != nil {
		t.Fatalf("SDK progress polluted stdout: %v %q", err, out)
	}
	if receipt.Target != "sdk" || receipt.Before.Version != "v0.48.0" || receipt.After.Version != "v0.49.0" || receipt.After.Path != filepath.Join(dir, "go.mod") {
		t.Fatalf("SDK receipt does not reflect module: %+v", receipt)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	expectedDir := dir
	if runtime.GOOS == "windows" {
		expectedDir = filepath.ToSlash(dir)
	}
	want := expectedDir + "|go1.26.6+auto|get " + sdkModulePath + "@v0.49.0\n" + expectedDir + "|go1.26.6+auto|mod tidy\n"
	if string(data) != want {
		t.Fatalf("Go resolver/toolchain semantics changed: %q", data)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.sum"), []byte("previous sum\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { commandError = runReposUpdateArgs([]string{"--in-place"}) })
	if commandError != nil {
		t.Fatal(commandError)
	}
	if err := json.Unmarshal([]byte(out), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Status != "updated" || receipt.Before.Version != receipt.After.Version {
		t.Fatalf("native Go work hidden behind current: %+v", receipt)
	}
	data, err = os.ReadFile(filepath.Join(dir, "go.sum"))
	if err != nil || string(data) != "fixture sum\n" {
		t.Fatal("same-pin fixture did not change go.sum")
	}
}

func TestUnifiedSDKPartialFailureHasNoSuccessReceipt(t *testing.T) {
	isolateUpdateTests(t)
	updateMetadataFixture(t)
	dir := sdkUpdateFixture(t, "")
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = env ]; then printf 'auto\\ngo1.26.6\\noff\\n'; exit 0; fi\nif [ \"$1\" = get ]; then printf 'module fixture\\n\\ngo 1.26.0\\n\\nrequire " + sdkModulePath + " v0.49.0\\n' > go.mod; exit 0; fi\nexit 17\n"
	testshell.Install(t, filepath.Join(bin, "go"), script)
	t.Setenv("PATH", bin)
	var commandError error
	out := captureStdout(t, func() { commandError = runReposUpdateArgs([]string{"--in-place"}) })
	if commandError == nil || out != "" || !strings.Contains(commandError.Error(), "SDK files may have changed") {
		t.Fatalf("partial SDK failure misreported: %v %q", commandError, out)
	}
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil || !strings.Contains(string(data), "v0.49.0") {
		t.Fatal("fixture did not exercise a partial module update")
	}
}

func TestVersionReportKeepsSDKLatestSeparateFromEngineLatest(t *testing.T) {
	isolateUpdateTests(t)
	updateMetadataFixture(t)
	sdkUpdateFixture(t, "")
	updateFetchLatest = func(context.Context) (string, error) { return "v0.80.0", nil }
	updateSDKVersion = func(context.Context, string) (string, error) { return "v0.48.0", nil }
	report := gatherVersionReport(false)
	if report.Project == nil || report.Project.SDKPin != "v0.48.0" || report.Project.SDKLatest != "v0.48.0" || report.Project.SDKBehind {
		t.Fatalf("engine release contaminated SDK comparison: %+v", report.Project)
	}
}

func TestUpdateSaysWhenThePublishedCommitCannotBeLookedUp(t *testing.T) {
	isolateUpdateTests(t)
	clean := false
	updateLookupRevision = func(context.Context, string) (string, error) { return "", errors.New("tag lookup refused") }
	updateLookupRelease = func(context.Context, string) error { return nil }
	updateReadInstalled = func() updateIdentity {
		return updateIdentity{
			Version: "v0.53.0-0.20260916172407-926a5e82d62d", Revision: strings.Repeat("b", 40), Dirty: &clean,
			Path: filepath.Join(os.Getenv("HOME"), "installed"),
		}
	}
	updateDownloadInstall = func(version, path string) (installedRelease, error) {
		return installedRelease{path: path, version: version, digest: strings.Repeat("a", 64)}, nil
	}
	var err error
	diagnostics := captureStderr(t, func() { _, err = updateBinary("v0.52.8", false, false) })
	if err != nil {
		t.Fatal(err)
	}
	want := "could not check whether the installed build is v0.52.8: tag lookup refused"
	wantDiagnostics := "update: " + want + "; replacement will use verified release assets\n" +
		"updating sparkwing: " + updateIdentityLabel(updateReadInstalled()) + " -> v0.52.8\n"
	if diagnostics != wantDiagnostics {
		t.Errorf("update diagnostics = %q, want %q", diagnostics, wantDiagnostics)
	}
	if report := gatherUpdateCheck("cli", "v0.52.8", false, false); report.Reason != want {
		t.Errorf("update check reason = %q, want %q", report.Reason, want)
	}
}

func TestUpdateRefusalNamesTheInstalledDestination(t *testing.T) {
	isolateUpdateTests(t)
	directory := t.TempDir()
	missing := filepath.Join(directory, "missing")
	_, missingErr := os.Lstat(missing)
	for _, tc := range []struct{ name, path, want string }{
		{"missing file", missing, "update: inspect installed destination: " + missingErr.Error()},
		{"directory", directory, "update: installed destination " + directory + " is not a regular file; install sparkwing as a regular file there"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updateReadInstalled = func() updateIdentity { return updateIdentity{Version: "v0.49.0", Path: tc.path} }
			if _, err := updateBinary("v0.49.0", false, false); err == nil || err.Error() != tc.want {
				t.Fatalf("update = %v, want %q", err, tc.want)
			}
		})
	}
}
