package engine

import (
	"context"
	"debug/buildinfo"
	"errors"
	"os"
	"runtime"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
)

var installedExecutable = os.Executable

func InstalledExecutable() (string, error) {
	return installedExecutable()
}

// UseInstalledExecutableForTest makes replacement pins resolve to the executable locate returns instead of the
// running one. A go test binary records its main package as <package>.test, which the retained-engine check refuses,
// so a CLI test suite that drives replacement pins in process supplies a real build of the CLI.
func UseInstalledExecutableForTest(locate func() (string, error)) {
	installedExecutable = locate
}

func installedEngineVersion() (string, error) {
	path, err := installedExecutable()
	if err != nil {
		return "", err
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return "", err
	}
	version, err := executableVersion(info)
	if err != nil || version != "" {
		return version, err
	}
	return "(devel)", nil
}

func installedEngine(ctx context.Context, pin engineid.Pin, target releaseasset.Target) (Resolved, error) {
	path, err := installedExecutable()
	if err != nil {
		return Resolved{}, err
	}
	return replacementEngineAt(ctx, pin, target, path, "", nil)
}

func replacementEngineAt(ctx context.Context, pin engineid.Pin, target releaseasset.Target, path, accepted string, stamp fileStamper) (Resolved, error) {
	retained := accepted != ""
	if err := ctx.Err(); err != nil {
		return Resolved{}, err
	}
	if (pin.SDK != engineid.GoSDK && pin.SDK != engineid.TypeScriptSDK) || pin.Replacement == "" || target != (releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}) {
		return Resolved{}, invalid("SDK replacement requires this machine's installed Sparkwing engine", "Run the pipeline on the installed CLI's platform.")
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return Resolved{}, err
	}
	if retained {
		settings := make(map[string]string, len(info.Settings))
		for _, setting := range info.Settings {
			settings[setting.Key] = setting.Value
		}
		if settings["GOOS"] != target.GOOS || settings["GOARCH"] != target.GOARCH || (info.Path != HostModule+"/cmd/"+string(target.Binary) && info.Path != HostModule+"/cmd/"+string(releaseasset.SparkwingRunner)) {
			return Resolved{}, integrity(errors.New("retained executable does not match the native Sparkwing target"))
		}
		stat, err := os.Stat(path)
		if err != nil {
			return Resolved{}, err
		}
		if !stat.Mode().IsRegular() || (runtime.GOOS != "windows" && stat.Mode().Perm()&0o100 == 0) {
			return Resolved{}, integrity(errors.New("retained engine is not executable"))
		}
	}
	version, err := executableVersion(info)
	if err != nil {
		return Resolved{}, err
	}
	if version == "" {
		version = "(devel)"
	}
	var digest string
	if retained {
		digest, err = retainedMemo(path, pin, target).sum(ctx, path, accepted, stamp)
	} else {
		digest, err = executableDigest(ctx, path)
	}
	if err != nil {
		return Resolved{}, err
	}
	resolved := Resolved{
		Identity: engineid.Identity{Pin: pin, Version: version, ManifestDigest: digest}, Target: target, AssetDigest: digest, Executable: path,
		Notices: []engineid.Notice{PinDisabledNotice(version)}, stamp: stamp,
	}
	if retained {
		resolved.retainedExecutable = path
		resolved.retainedIdentity = resolved.Identity
		resolved.Notices[0].Reason = "SDK replacement: engine pinning is off for this run; using the accepted local engine."
	}
	return resolved, nil
}

func PinDisabledNotice(version string) engineid.Notice {
	return engineid.Notice{Kind: engineid.NoticePinDisabled, Version: version, Reason: "SDK replacement: engine pinning is off for this run; using the installed CLI's engine."}
}

func executableDigest(ctx context.Context, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	digest, err := hashFile(ctx, file)
	if err := errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	return digest, nil
}

func (r *Resolver) replacementEngine(ctx context.Context, pin engineid.Pin, target releaseasset.Target) (Resolved, error) {
	installed := r.installed
	if installed == nil {
		installed = installedExecutable
	}
	path, err := installed()
	if err != nil {
		return Resolved{}, err
	}
	resolved, err := replacementEngineAt(ctx, pin, target, path, "", nil)
	if err != nil || r.config.LocalBuildDirectory == "" {
		return resolved, err
	}
	path, _, err = RetainExecutable(r.config.LocalBuildDirectory, path, resolved.AssetDigest)
	if err != nil {
		return Resolved{}, err
	}
	return replacementEngineAt(ctx, pin, target, path, resolved.AssetDigest, r.stamper())
}
