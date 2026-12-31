package sparks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/sparkwing-dev/sparkwing/internal/gotoolchain"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"

	"golang.org/x/mod/modfile"
)

const OverlayModfileName = ".resolved.mod"

const overlaySumfileName = ".resolved.sum"

const goModFilename = "go.mod"

func writeOverlay(ctx context.Context, sparkwingDir string, resolved map[string]string) (bool, error) {
	ctx = gotoolchain.WithSession(ctx, nil, nil)
	if sparkwingDir == "" {
		return false, errors.New("sparks: sparkwingDir must not be empty")
	}
	goModPath := filepath.Join(sparkwingDir, goModFilename)
	raw, err := os.ReadFile(goModPath)
	if err != nil {
		return false, fmt.Errorf("sparks: read %s: %w", goModPath, err)
	}
	beforeGoMod := append([]byte(nil), raw...)

	overlayBytes, err := buildOverlay(raw, goModPath, resolved)
	if err != nil {
		return false, err
	}

	overlayPath := filepath.Join(sparkwingDir, OverlayModfileName)
	sumPath := filepath.Join(sparkwingDir, overlaySumfileName)

	existing, err := os.ReadFile(overlayPath)
	if err == nil && bytes.Equal(existing, overlayBytes) {
		if len(resolved) > 0 {
			if err := repairSum(ctx, sparkwingDir, overlayPath, sumPath); err != nil {
				return false, err
			}
		}
		if err := ensureGitignore(ctx, sparkwingDir); err != nil {
			return false, err
		}
		if err := assertGoModUntouched(goModPath, beforeGoMod); err != nil {
			return false, err
		}
		return false, nil
	}

	// safety: every run comes through here without the project lock, and the go command of another
	// run may be reading the overlay, so it is rewritten under the file lock go takes. No go command
	// reads the empty file a first run creates, because each run writes the overlay before it starts go.
	if err := createMissing(overlayPath); err != nil {
		return false, err
	}
	if err := userconfig.EditUnderFileLock(ctx, overlayPath, func([]byte) ([]byte, error) { return overlayBytes, nil }); err != nil {
		return false, fmt.Errorf("sparks: write overlay: %w", err)
	}

	if len(resolved) > 0 {
		if err := materializeSum(ctx, sparkwingDir, overlayPath, sumPath); err != nil {
			return false, err
		}
	} else {
		if err := createMissing(sumPath); err != nil {
			return false, err
		}
	}

	if err := ensureGitignore(ctx, sparkwingDir); err != nil {
		return false, err
	}
	if err := assertGoModUntouched(goModPath, beforeGoMod); err != nil {
		return false, err
	}
	return true, nil
}

func buildOverlay(rawGoMod []byte, goModPath string, resolved map[string]string) ([]byte, error) {
	f, err := modfile.Parse(goModPath, rawGoMod, nil)
	if err != nil {
		return nil, fmt.Errorf("sparks: parse go.mod: %w", err)
	}
	seen := make(map[string]bool, len(resolved))
	for _, req := range f.Require {
		if newVer, ok := resolved[req.Mod.Path]; ok {
			seen[req.Mod.Path] = true
			if req.Mod.Version == newVer {
				continue
			}
			if err := f.AddRequire(req.Mod.Path, newVer); err != nil {
				return nil, fmt.Errorf("sparks: AddRequire %s: %w", req.Mod.Path, err)
			}
		}
	}
	for _, mod := range slices.Sorted(maps.Keys(resolved)) {
		if seen[mod] {
			continue
		}
		if err := f.AddRequire(mod, resolved[mod]); err != nil {
			return nil, fmt.Errorf("sparks: AddRequire %s: %w", mod, err)
		}
	}
	f.Cleanup()
	formatted, err := f.Format()
	if err != nil {
		return nil, fmt.Errorf("sparks: format overlay: %w", err)
	}
	return formatted, nil
}

// safety: an unchanged overlay still gets a missing sum materialized, because
// an earlier materialization may have failed after writing the overlay.
func repairSum(ctx context.Context, workDir, overlayPath, sumPath string) error {
	if _, present := goWorkInScope(workDir); present {
		return nil
	}
	_, err := os.Stat(sumPath)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("sparks: stat %s: %w", sumPath, err)
	}
	return materializeSum(ctx, workDir, overlayPath, sumPath)
}

func materializeSum(ctx context.Context, workDir, overlayPath, sumPath string) error {
	if work, present := goWorkInScope(workDir); present {
		fmt.Fprintf(os.Stderr,
			"sparks: %s in effect; skipping .resolved.sum materialization "+
				"(workspace mode resolves modules from go.work, not the overlay).\n",
			work,
		)
		return nil
	}
	env, err := gotoolchain.BuildEnv(ctx, workDir, nil, overlayPath)
	if err != nil {
		return err
	}
	cmd := procenv.ControlCommandContext(ctx, env, "go", "mod", "download",
		"-modfile="+overlayPath, "all")
	cmd.Dir = workDir

	out, err := cmd.CombinedOutput()
	if err != nil {
		if explanation := gotoolchain.ExplainOutput(ctx, string(out), env); explanation != nil {
			return explanation
		}
		return fmt.Errorf("sparks: go mod download -modfile=%s all: %w: %s",
			overlayPath, err, string(out))
	}
	// bug: a module set fully satisfied by replace directives downloads nothing
	// and writes no sum, which would otherwise read as a materialization that
	// never ran and repeat this download on every resolve.
	return createMissing(sumPath)
}

// safety: it opens without truncating, because another run may have just written the file.
func createMissing(path string) error {
	file, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("sparks: create %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("sparks: create %s: %w", path, err)
	}
	return nil
}

func goWorkInScope(workDir string) (string, bool) {
	switch env := os.Getenv("GOWORK"); env {
	case "off":
		return "", false
	case "":
	default:
		// #nosec G703 -- the GOWORK path comes from this process's own environment
		if fi, err := os.Stat(env); err == nil && fi.Mode().IsRegular() {
			return env, true
		}
		return "", false
	}
	dir := workDir
	for {
		candidate := filepath.Join(dir, "go.work")
		if fi, err := os.Stat(candidate); err == nil && fi.Mode().IsRegular() {
			return candidate, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func assertGoModUntouched(path string, before []byte) error {
	after, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("sparks: re-read go.mod: %w", err)
	}
	if !bytes.Equal(before, after) {
		return fmt.Errorf("sparks: go.mod was modified during overlay generation; this is a bug in internal/sparks")
	}
	return nil
}

func overlayIgnore(sparkwingDir string) (target string, lines []string) {
	// safety: an ancestor's .git belongs to someone else, and an anchored pattern
	// written there would not match this project's files anyway.
	target = filepath.Join(sparkwingDir, ".gitignore")
	lines = []string{OverlayModfileName, overlaySumfileName}
	if projectRoot := filepath.Dir(sparkwingDir); isGitCheckoutRoot(projectRoot) {
		target = filepath.Join(projectRoot, ".gitignore")
		if filepath.Base(sparkwingDir) == ".sparkwing" {
			lines = []string{".sparkwing/.resolved.*"}
		} else {
			lines = []string{
				path.Join(filepath.Base(sparkwingDir), OverlayModfileName),
				path.Join(filepath.Base(sparkwingDir), overlaySumfileName),
			}
		}
	}
	return target, lines
}

func ensureGitignore(ctx context.Context, sparkwingDir string) error {
	target, lines := overlayIgnore(sparkwingDir)
	// safety: every run comes through here, so one that needs no edit must not wait behind
	// a command holding the project; the file is read again under the lock before a write.
	if _, missing, err := missingIgnoreLines(target, lines); err != nil || len(missing) == 0 {
		return err
	}
	project, err := userconfig.LockProject(ctx, sparkwingDir)
	if err != nil {
		return fmt.Errorf("sparks: %w", err)
	}
	defer project.Unlock()
	return addOverlayIgnore(project)
}

func addOverlayIgnore(project *userconfig.LockedProject) error {
	target, lines := overlayIgnore(project.Dir())
	existing, missing, err := missingIgnoreLines(target, lines)
	if err != nil || len(missing) == 0 {
		return err
	}
	var buf bytes.Buffer
	if len(existing) > 0 {
		buf.Write(existing)
		if !bytes.HasSuffix(existing, []byte("\n")) {
			buf.WriteByte('\n')
		}
	}
	buf.WriteString("\n# sparks overlay modfile (generated, do not commit)\n")
	for _, line := range missing {
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(target, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("sparks: write .gitignore: %w", err)
	}
	return nil
}

func missingIgnoreLines(target string, lines []string) (existing []byte, missing []string, err error) {
	existing, err = os.ReadFile(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("sparks: read .gitignore: %w", err)
	}
	current := string(existing)
	for _, line := range lines {
		if !gitignoreContains(current, line) {
			missing = append(missing, line)
		}
	}
	return existing, missing, nil
}

func isGitCheckoutRoot(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func gitignoreContains(gitignore, line string) bool {
	for _, l := range bytes.Split([]byte(gitignore), []byte("\n")) {
		if string(bytes.TrimSpace(l)) == line {
			return true
		}
	}
	return false
}
