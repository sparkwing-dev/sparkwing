package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"

	strictjson "sigs.k8s.io/json"
)

const (
	sdkInstallAttempts = 1
	sdkInstallTimeout  = 10 * time.Minute
)

// SDKInstallRequest gives the verified matching engine its acquired source and filtered install base.
type SDKInstallRequest struct {
	Directory           string           `json:"directory"`
	PipelineDir         string           `json:"pipeline_dir"`
	ExecutableDirectory string           `json:"executable_directory,omitempty"`
	SDK                 engineid.SDKKind `json:"sdk"`
	NoBincache          bool             `json:"no_bincache,omitempty"`
	HashAllFiles        bool             `json:"hash_all_files,omitempty"`
	Environment         []string         `json:"-"`
	Masker              *secrets.Masker  `json:"-"`
}

// UnmarshalJSON refuses ambiguous requests and credentials sent through the input pipe.
func (r *SDKInstallRequest) UnmarshalJSON(body []byte) error {
	type request SDKInstallRequest
	var decoded request
	failures, err := strictjson.UnmarshalStrict(body, &decoded)
	if err := errors.Join(err, errors.Join(failures...)); err != nil {
		return err
	}
	*r = SDKInstallRequest(decoded)
	return nil
}

// SDKCache describes pipeline executable reuse; bytes exclude dependency-tool traffic.
type SDKCache struct {
	Outcome      string `json:"outcome"`
	BytesFetched *int64 `json:"bytes_fetched,omitempty"`
}

// Valid restricts public cache diagnostics to fixed outcomes and nonnegative byte counts.
func (c SDKCache) Valid() bool {
	return (c.Outcome == "hit" || c.Outcome == "miss" || c.Outcome == "compile") && (c.BytesFetched == nil || *c.BytesFetched >= 0)
}

// SDKCommand names the locally built Go command or Node/main command without protocol argv.
type SDKCommand struct {
	Cache            *SDKCache `json:"cache,omitempty"`
	Directory        string    `json:"directory"`
	Command          []string  `json:"command"`
	CachedExecutable string    `json:"cached_executable,omitempty"`
	ownedDirectory   string
}

// Close removes the installation-owned executable after its consumers finish.
func (c SDKCommand) Close() error {
	if c.ownedDirectory == "" {
		return nil
	}
	return os.RemoveAll(c.ownedDirectory)
}

// InstallSDK installs the SDK using its verified matching engine and filtered environment.
func (r Resolved) InstallSDK(ctx context.Context, request SDKInstallRequest) (_ SDKCommand, resultErr error) {
	if err := ctx.Err(); err != nil {
		return SDKCommand{}, err
	}
	dir, err := request.PipelineDirectory()
	if err != nil {
		return SDKCommand{}, err
	}
	pin, err := ReadPin(dir, request.SDK)
	if err != nil {
		return SDKCommand{}, err
	}
	if pin != r.Identity.Pin {
		return SDKCommand{}, integrity(errors.New("checkout SDK pin changed after engine selection"))
	}
	if err := r.verifyInstalledEngine(ctx); err != nil {
		return SDKCommand{}, err
	}
	masker := request.Masker
	if masker == nil {
		masker = secrets.NewMasker()
	}
	environment, err := procenv.Build(procenv.Install, procenv.Base{Local: true, Captured: request.Environment, Masker: masker}, procenv.Runtime{})
	if err != nil {
		return SDKCommand{}, err
	}
	ownedDirectory := ""
	if request.SDK == engineid.GoSDK {
		ownedDirectory, err = os.MkdirTemp("", "sparkwing-sdk-executable-")
		if err != nil {
			return SDKCommand{}, err
		}
		request.ExecutableDirectory = ownedDirectory
		defer func() {
			if resultErr != nil {
				resultErr = errors.Join(resultErr, os.RemoveAll(ownedDirectory))
			}
		}()
	}
	body, err := json.Marshal(request)
	if err != nil {
		return SDKCommand{}, err
	}
	// safety: verification selects an absolute executable; PATH cannot substitute the ambient CLI.
	command := procenv.Command(
		environment, r.Executable, "__sdk-install",
	)
	command.Dir, command.Stdin = dir, bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := runSDKInstaller(ctx, command, sdkInstallTimeout); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			if failure, diagnosticErr := hosterr.LastDiagnostic(stderr.String()); diagnosticErr == nil {
				switch failure.Code {
				case apierr.PlanFailed:
					return SDKCommand{}, masker.Error(failure)
				case apierr.BadRequest, apierr.InvalidArgs, apierr.Conflict, hosterr.IntegrityFailure:
					return SDKCommand{}, fmt.Errorf("selected engine SDK installation: %w: %w", masker.Error(failure), err)
				}
			}
		}
		return SDKCommand{}, errors.Join(ctx.Err(), fmt.Errorf("selected engine SDK installation: %w: %s", err, masker.Mask(installerDiagnostic(stderr.String()))))
	}
	diagnostic := masker.Mask(stderr.String())
	if _, err := fmt.Fprint(os.Stderr, diagnostic); err != nil {
		return SDKCommand{}, err
	}
	var result SDKCommand
	if err := decodeUniqueJSON(stdout.Bytes(), &result); err != nil {
		return SDKCommand{}, errors.New("selected engine returned an invalid SDK command")
	}
	if !filepath.IsAbs(result.Directory) || len(result.Command) == 0 || !filepath.IsAbs(result.Command[0]) {
		return SDKCommand{}, errors.New("selected engine returned an incomplete SDK command")
	}
	for _, arg := range result.Command {
		if strings.ContainsRune(arg, 0) || arg == "--sw-node-protocol" || arg == "--import" || strings.HasPrefix(arg, "--import=") || arg == "--require" || strings.HasPrefix(arg, "--require=") {
			return SDKCommand{}, errors.New("selected engine returned protocol arguments or a preload in its SDK command")
		}
	}
	if request.SDK == engineid.GoSDK {
		name := "pipeline"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if len(result.Command) != 1 || result.Command[0] != filepath.Join(ownedDirectory, name) {
			return SDKCommand{}, errors.New("selected engine returned an unowned Go executable")
		}
		info, err := os.Lstat(result.Command[0])
		if err != nil {
			return SDKCommand{}, err
		}
		if !info.Mode().IsRegular() {
			return SDKCommand{}, errors.New("selected engine returned a nonregular Go executable")
		}
	}
	if result.Cache != nil && !result.Cache.Valid() {
		result.Cache = nil
	}
	result.ownedDirectory = ownedDirectory
	return result, nil
}

// safety: the installer CLI ends a failure with a JSON envelope because its stdout
// is not a terminal; the run's failure text shows that envelope as a plain line.
func installerDiagnostic(stderr string) string {
	text := strings.TrimSpace(stderr)
	start := strings.LastIndexByte(text, '\n') + 1
	failure, err := hosterr.LastDiagnostic(text)
	if err != nil {
		return text
	}
	line := failure.Message
	if failure.Hint != "" {
		line += "\nhint: " + failure.Hint
	}
	return text[:start] + line
}

func runSDKInstaller(ctx context.Context, command *exec.Cmd, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := runSDKInstallProcess(ctx, command); err != nil {
		return fmt.Errorf("SDK install failed after %d attempt (deadline %s): %w", sdkInstallAttempts, timeout, errors.Join(ctx.Err(), err))
	}
	return nil
}

// PipelineDirectory resolves the acquired pipeline without escaping its checkout.
func (request SDKInstallRequest) PipelineDirectory() (string, error) {
	if !filepath.IsAbs(request.Directory) || (request.PipelineDir != "" && !filepath.IsLocal(request.PipelineDir)) {
		return "", errors.New("SDK installation requires an absolute checkout and a relative pipeline directory")
	}
	root, err := filepath.EvalSymlinks(request.Directory)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, request.PipelineDir))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("SDK pipeline directory escapes the acquired checkout")
	}
	return dir, nil
}

func (r Resolved) verifyInstalledEngine(ctx context.Context) error {
	if r.Identity.Pin.Replacement != "" {
		var current Resolved
		var err error
		if r.retainedExecutable != "" {
			if r.Identity != r.retainedIdentity {
				return integrity(errors.New("SDK installation requires the accepted local engine identity"))
			}
			current, err = replacementEngineAt(ctx, r.Identity.Pin, r.Target, r.retainedExecutable, r.Identity.ManifestDigest, r.stamp)
		} else {
			current, err = installedEngine(ctx, r.Identity.Pin, r.Target)
		}
		if err == nil && (current.Identity != r.Identity || current.AssetDigest != r.AssetDigest || current.Executable != r.Executable) {
			err = integrity(errors.New("SDK installation requires the exact selected replacement-pin engine"))
		}
		return err
	}
	version := r.Identity.Version
	if r.Identity != r.verifiedIdentity || !releaseVersion(version) || !validDigest(r.Identity.ManifestDigest) || !validDigest(r.AssetDigest) || !filepath.IsAbs(r.Executable) || r.Target != (releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}) {
		return integrity(errors.New("SDK installation requires this machine's exact verified Sparkwing engine"))
	}
	verified := r.verification
	if verified == nil || verified.executable != r.Executable || verified.version != version || verified.target != r.Target || verified.manifestDigest != r.Identity.ManifestDigest || verified.assetDigest != r.AssetDigest {
		return integrity(errors.New("installed engine differs from the selected release"))
	}
	if err := verified.check(ctx, r.stamp); err != nil {
		return cachedIntegrity(r.Executable, err)
	}
	return nil
}
