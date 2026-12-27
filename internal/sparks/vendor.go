package sparks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
)

const vendoredDirName = "sparks"

type VendorResult struct {
	ModulePath string

	Version string

	Dest string

	RelReplace string
}

func Vendor(ctx context.Context, sparkwingDir, modulePath string) (*VendorResult, error) {
	if sparkwingDir == "" {
		return nil, errors.New("sparks: sparkwingDir must not be empty")
	}
	modulePath = strings.TrimSpace(modulePath)
	if modulePath == "" {
		return nil, errors.New("sparks: module path must not be empty")
	}
	base := path.Base(modulePath)
	dest := filepath.Join(sparkwingDir, vendoredDirName, base)
	version, err := plannedVersion(ctx, sparkwingDir, modulePath, dest)
	if err != nil {
		return nil, err
	}

	srcDir, resolvedVer, err := DownloadModule(ctx, sparkwingDir, modulePath, version)
	if err != nil {
		return nil, err
	}

	relReplace := "./" + path.Join(vendoredDirName, base)
	if err := installVendored(ctx, sparkwingDir, modulePath, srcDir, dest, relReplace); err != nil {
		return nil, err
	}

	return &VendorResult{
		ModulePath: modulePath,
		Version:    resolvedVer,
		Dest:       dest,
		RelReplace: relReplace,
	}, nil
}

// safety: locked, because a concurrent run rewrites go.mod in place and a half-read file
// would silently select the latest version.
func plannedVersion(ctx context.Context, sparkwingDir, modulePath, dest string) (string, error) {
	unlock, err := userconfig.LockProject(ctx, filepath.Dir(sparkwingDir))
	if err != nil {
		return "", fmt.Errorf("sparks: %w", err)
	}
	defer unlock()
	goModPath := filepath.Join(sparkwingDir, goModFilename)
	raw, err := os.ReadFile(goModPath)
	if err != nil {
		return "", fmt.Errorf("sparks: read %s: %w", goModPath, err)
	}
	if err := refuseExisting(dest); err != nil {
		return "", err
	}
	if version := requiredVersion(raw, goModPath, modulePath); version != "" {
		return version, nil
	}
	return "latest", nil
}

// safety: the lock is held through tidy, which loads every vendored tree and refuses a go.mod
// that changes while it works, so a concurrent run would fail both.
func installVendored(ctx context.Context, sparkwingDir, modulePath, srcDir, dest, relReplace string) error {
	unlock, err := userconfig.LockProject(ctx, filepath.Dir(sparkwingDir))
	if err != nil {
		return fmt.Errorf("sparks: %w", err)
	}
	defer unlock()
	if err := refuseExisting(dest); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("sparks: create %s: %w", filepath.Dir(dest), err)
	}
	if err := copyModuleTree(srcDir, dest); err != nil {
		return err
	}
	if err := makeTreeWritable(dest); err != nil {
		return err
	}
	goModPath := filepath.Join(sparkwingDir, goModFilename)
	raw, err := os.ReadFile(goModPath)
	if err != nil {
		return fmt.Errorf("sparks: read %s: %w", goModPath, err)
	}
	if err := addReplaceDirective(goModPath, raw, modulePath, relReplace); err != nil {
		return err
	}
	return goModTidy(ctx, sparkwingDir)
}

func refuseExisting(dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("sparks: %s already exists; refusing to overwrite (delete it first to re-vendor)", dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sparks: stat %s: %w", dest, err)
	}
	return nil
}

func requiredVersion(rawGoMod []byte, goModPath, modulePath string) string {
	f, err := modfile.Parse(goModPath, rawGoMod, nil)
	if err != nil {
		return ""
	}
	for _, req := range f.Require {
		if req.Mod.Path == modulePath {
			return req.Mod.Version
		}
	}
	return ""
}

type modDownloadJSON struct {
	Path    string
	Version string
	Dir     string
	Error   string
}

// DownloadModule resolves modulePath@version through the Go module proxy and
// returns the module cache directory holding it and the version the proxy
// picked. It runs `go mod download` with sparkwingDir as the working directory,
// so the pipeline module's own proxy and private settings apply.
func DownloadModule(ctx context.Context, sparkwingDir, modulePath, version string) (dir, resolved string, err error) {
	cmd := procenv.ControlCommandContext(ctx, os.Environ(), "go", "mod", "download", "-json", modulePath+"@"+version)
	cmd.Dir = sparkwingDir

	out, runErr := cmd.Output()
	if len(out) == 0 && runErr != nil {
		var exit *exec.ExitError
		if errors.As(runErr, &exit) {
			runErr = fmt.Errorf("%w: %s", runErr, bytes.TrimSpace(exit.Stderr))
		}
		return "", "", fmt.Errorf("sparks: go mod download %s@%s: %w", modulePath, version, runErr)
	}
	var info modDownloadJSON
	if jerr := json.Unmarshal(out, &info); jerr != nil {
		return "", "", fmt.Errorf("sparks: decode go mod download output: %w", jerr)
	}
	if info.Error != "" {
		return "", "", fmt.Errorf("sparks: go mod download %s@%s: %s", modulePath, version, info.Error)
	}
	if info.Dir == "" {
		return "", "", fmt.Errorf("sparks: go mod download %s@%s returned no directory", modulePath, version)
	}
	return info.Dir, info.Version, nil
}

func copyModuleTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		if rel == "vendor" && d.IsDir() {
			return filepath.SkipDir
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return copyFile(p, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("sparks: open %s: %w", src, err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("sparks: create %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("sparks: copy %s: %w", dst, err)
	}
	return out.Close()
}

func makeTreeWritable(root string) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		return dir.Chmod(rel, info.Mode()|0o200)
	})
}

func addReplaceDirective(goModPath string, rawGoMod []byte, modulePath, relReplace string) error {
	f, err := modfile.Parse(goModPath, rawGoMod, nil)
	if err != nil {
		return fmt.Errorf("sparks: parse %s: %w", goModPath, err)
	}
	if err := f.AddReplace(modulePath, "", relReplace, ""); err != nil {
		return fmt.Errorf("sparks: add replace for %s: %w", modulePath, err)
	}
	f.Cleanup()
	formatted, err := f.Format()
	if err != nil {
		return fmt.Errorf("sparks: format %s: %w", goModPath, err)
	}
	if err := userconfig.RewriteUnderFileLock(goModPath, formatted); err != nil {
		return fmt.Errorf("sparks: write %s: %w", goModPath, err)
	}
	return nil
}

func goModTidy(ctx context.Context, sparkwingDir string) error {
	cmd := procenv.ControlCommandContext(ctx, os.Environ(), "go", "mod", "tidy")
	cmd.Dir = sparkwingDir

	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("sparks: go mod tidy: %w: %s", err, string(out))
	}
	return nil
}
