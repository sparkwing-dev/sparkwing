package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	"golang.org/x/mod/semver"

	"github.com/sparkwing-dev/sparkwing/internal/buildinfo"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/gotoolchain"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
)

const (
	updateRepo             = "sparkwing-dev/sparkwing"
	defaultUpdateAssetBase = "https://github.com/" + updateRepo + "/releases/download"
	maxAssetBytes          = 512 << 20
	maxMetadataBytes       = 1 << 20
)

var (
	updateFetchLatest     = fetchLatestReleaseContext
	updateSDKVersion      = resolveSDKUpdateVersion
	updateDownloadInstall = downloadAndInstall
	updateBaseURL         = defaultUpdateAssetBase
	updateVerifyKey       ed25519.PublicKey
)

func validUpdateVersion(version string) bool {
	return semver.IsValid(version) && semver.Canonical(version) == version
}

type downgradeKind int

const (
	downgradeAllowed downgradeKind = iota

	downgradeRebaseline

	downgradeNeedsForce
)

func classifyDowngrade(current, resolved string) downgradeKind {
	if !isSemver(current) || !isSemver(resolved) || semver.Compare(resolved, current) >= 0 {
		return downgradeAllowed
	}
	if isResolvableModuleVersion(current) {
		return downgradeNeedsForce
	}
	return downgradeRebaseline
}

func updateBinary(version string, force, overrideHold bool) (updateReceipt, error) {
	result := updateReceipt{Kind: "update", Tool: "sparkwing", Target: "cli", Strategy: "release"}
	if engine.QATrust {
		return result, errors.New("update: a QA build updates only by installing the next QA pre-release from https://qa-releases.sparkwing.dev")
	}
	ctx, cancel := context.WithTimeout(context.Background(), versionFetchTimeout)
	defer cancel()
	resolved, err := resolveUpdateVersion(ctx, version, false)
	if err != nil {
		return result, err
	}
	identity := updateReadInstalled()
	current := identity.Version

	currentBin := identity.Path
	if currentBin == "" || !filepath.IsAbs(currentBin) {
		return result, errors.New("update: installed destination could not be established")
	}
	currentFile, err := os.Lstat(currentBin)
	if err != nil {
		return result, fmt.Errorf("update: inspect installed destination: %w", err)
	}
	if !currentFile.Mode().IsRegular() {
		return result, fmt.Errorf("update: installed destination %s is not a regular file; install sparkwing as a regular file there", currentBin)
	}
	result.Before = identity
	hold := resolveVersionHold()
	if hold.Error != "" {
		return result, fmt.Errorf("update refused: %s", hold.Error)
	}
	targetRevision, revisionErr := publishedVersionRevision(ctx, identity, resolved)
	lookupFailed := revisionErr != nil && !errors.Is(revisionErr, errNotPseudoVersion)
	verified, local, provenanceReason := installedReleaseProvenance(ctx, identity)
	if revisionErr == nil {
		if reconciled, ok := reconcilePublishedVersionAtRevision(identity, resolved, targetRevision); ok {
			identity = reconciled
			current = identity.Version
			verified, local, provenanceReason = true, false, ""
		}
	}
	if lookupFailed {
		provenanceReason = opsview.DisplayText(revisionErr.Error())
	}
	if resolved == current && verified {
		result.Status = "current"
		result.After = identity
		return result, nil
	}
	if !verified {
		fmt.Fprintf(os.Stderr, "update: %s; replacement will use verified release assets\n", provenanceReason)
	}
	if hold.Value != "" && exceedsHold(resolved, hold.Value) {
		if !overrideHold {
			return result, holdRefusal(resolved, hold)
		}
		fmt.Fprintf(os.Stderr, "update: crossing operator version hold %s (%s) via --override-hold\n", opsview.DisplayText(hold.Value), opsview.DisplayText(hold.Source))
	}
	downgrade := classifyDowngrade(current, resolved)
	if local && downgrade == downgradeNeedsForce {
		downgrade = downgradeRebaseline
	}
	switch downgrade {
	case downgradeNeedsForce:
		if !force {
			return result, fmt.Errorf("update: %s is older than the installed %s; re-run with --force to downgrade", resolved, current)
		}
	case downgradeRebaseline:
		if !lookupFailed {
			fmt.Fprintf(os.Stderr, "update: installed %s is an unpublished build; re-baselining to the published %s\n", current, resolved)
		}
	}
	fmt.Fprintf(os.Stderr, "updating sparkwing: %s -> %s\n", updateIdentityLabel(identity), resolved)
	installed, err := updateDownloadInstall(resolved, currentBin)
	if err != nil {
		return result, fmt.Errorf("update: verified release install failed: %w", err)
	}
	result.Status = "updated"
	result.After = installedReleaseIdentity(installed, resolved, targetRevision)
	result.ResolvedRelease = resolved
	result.Digest = installed.digest
	return result, nil
}

func installedVersion() string {
	return buildinfo.Read("sparkwing", Version).Version
}

var Version string

type installedRelease struct {
	path    string
	version string
	digest  string
}

func downloadAndInstall(version, currentBin string) (installedRelease, error) {
	verified, err := fetchVerifiedRelease(version)
	if err != nil {
		return installedRelease{}, err
	}
	if err := installVerifiedAsset(verified, version, currentBin); err != nil {
		return installedRelease{}, err
	}
	return installedRelease{path: currentBin, version: version, digest: verified.digest}, nil
}

func currentReleaseTarget(binary releaseasset.Binary) releaseasset.Target {
	return releaseasset.Target{Binary: binary, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
}

func releaseBaseURL(version string) string { return updateBaseURL + "/" + version }

func fetchVerifiedRelease(version string) (verifiedReleaseAsset, error) {
	return fetchVerifiedReleaseTarget(version, currentReleaseTarget(releaseasset.Sparkwing))
}

func fetchVerifiedReleaseTarget(version string, target releaseasset.Target) (verifiedReleaseAsset, error) {
	asset, err := target.Name()
	if err != nil {
		return verifiedReleaseAsset{}, err
	}
	base := releaseBaseURL(version)

	tmpDir, err := os.MkdirTemp("", "sparkwing-update-")
	if err != nil {
		return verifiedReleaseAsset{}, fmt.Errorf("mkdir tmp: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	binPath := filepath.Join(tmpDir, asset)
	if err := downloadFile(base+"/"+asset, binPath, maxAssetBytes); err != nil {
		return verifiedReleaseAsset{}, fmt.Errorf("download %s: %w", asset, err)
	}
	assetSigPath := binPath + ".sig"
	if err := downloadFile(base+"/"+asset+".sig", assetSigPath, maxMetadataBytes); err != nil {
		return verifiedReleaseAsset{}, fmt.Errorf("download %s.sig: %w", asset, err)
	}
	sumsPath := filepath.Join(tmpDir, "SHA256SUMS")
	if err := downloadFile(base+"/SHA256SUMS", sumsPath, maxMetadataBytes); err != nil {
		return verifiedReleaseAsset{}, fmt.Errorf("download SHA256SUMS: %w", err)
	}
	sumsSigPath := sumsPath + ".sig"
	if err := downloadFile(base+"/SHA256SUMS.sig", sumsSigPath, maxMetadataBytes); err != nil {
		return verifiedReleaseAsset{}, fmt.Errorf("download SHA256SUMS.sig: %w", err)
	}
	assetBody, err := os.ReadFile(binPath)
	if err != nil {
		return verifiedReleaseAsset{}, err
	}
	assetSig, err := os.ReadFile(assetSigPath)
	if err != nil {
		return verifiedReleaseAsset{}, err
	}
	manifest, err := os.ReadFile(sumsPath)
	if err != nil {
		return verifiedReleaseAsset{}, err
	}
	manifestSig, err := os.ReadFile(sumsSigPath)
	if err != nil {
		return verifiedReleaseAsset{}, err
	}
	publicKeys, err := releasePublicKeys()
	if err != nil {
		return verifiedReleaseAsset{}, err
	}
	verified, err := releaseasset.Verify(publicKeys, manifest, manifestSig, target, assetBody, assetSig)
	if err != nil {
		return verifiedReleaseAsset{}, err
	}
	return fromSharedVerified(verified), nil
}

func cleanupStaleUpdate() {
	if runtime.GOOS != "windows" {
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	_ = os.Remove(self + ".old")
}

type httpStatusError struct{ code int }

func (e httpStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

func downloadFile(url, dst string, maxBytes int64) error {
	client := releaseasset.NewClient()
	defer client.CloseIdleConnections()
	body, err := releaseasset.Download(context.Background(), client, url, maxBytes)
	if err != nil {
		var status releaseasset.HTTPStatusError
		if errors.As(err, &status) {
			return httpStatusError{code: status.Code}
		}
		return err
	}
	return os.WriteFile(dst, body, 0o600) // #nosec G703 -- safety: dst is a validated release filename beneath the updater's private MkdirTemp staging directory.
}

func sha256OfFile(path string) (string, error) {
	// #nosec G703 -- a file the updater downloaded into its own staging directory
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func updateSDK(version string) (updateReceipt, error) {
	result := updateReceipt{Kind: "update", Tool: "sparkwing", Target: "sdk", Strategy: "release"}
	ctx, cancel := context.WithTimeout(context.Background(), versionFetchTimeout)
	defer cancel()
	dir, err := findSparkwingDir()
	if err != nil {
		return result, err
	}
	before, err := readSDKUpdateIdentity(dir)
	if err != nil {
		return result, err
	}
	result.Before = before.Identity
	resolved, err := updateSDKVersion(ctx, version)
	if err != nil {
		return result, err
	}
	target := sdkModulePath + "@" + resolved
	fmt.Fprintf(os.Stderr, "bumping pipeline SDK to %s\n", resolved)
	// safety: module downloads must not inherit the metadata lookup's three-second budget.
	buildCtx := gotoolchain.WithSession(context.WithoutCancel(ctx), nil, nil)
	if out, err := runGoModCmd(buildCtx, dir, "get", target); err != nil {
		return result, fmt.Errorf("go get failed; SDK files may have changed: %w: %s", err, out)
	} else if out != "" {
		fmt.Fprintln(os.Stderr, opsview.DisplayText(out))
	}
	if out, err := runGoModCmd(buildCtx, dir, "mod", "tidy"); err != nil {
		return result, fmt.Errorf("go mod tidy failed after go get; SDK files may have changed: %w: %s", err, out)
	} else if out != "" {
		fmt.Fprintln(os.Stderr, opsview.DisplayText(out))
	}
	after, err := readSDKUpdateIdentity(dir)
	if err != nil {
		return result, fmt.Errorf("read updated SDK pin: %w", err)
	}
	if after.Identity.Version != resolved {
		return result, fmt.Errorf("SDK files changed but the resulting pin is %q, expected %s", after.Identity.Version, resolved)
	}
	result.After = after.Identity
	result.ResolvedRelease = resolved
	result.Replacement = after.Replacement
	result.Status = "updated"
	return result, nil
}

func resolveSDKUpdateVersion(ctx context.Context, requested string) (string, error) {
	policy, err := engine.ReadIndex(ctx, time.Now())
	if err != nil {
		return "", err
	}
	sdk, _, err := engine.SelectSDK(policy, engineid.GoSDK, requested, time.Now())
	if err != nil {
		return "", err
	}
	if _, err := engine.SelectEngine(policy, sdk, time.Now()); err != nil {
		return "", err
	}
	return sdk.Version, nil
}

func fetchLatestSDK() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), versionFetchTimeout)
	defer cancel()
	return updateSDKVersion(ctx, "")
}
