package bincache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sparkwing-dev/sparkwing/internal/gotoolchain"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"

	"golang.org/x/mod/modfile"

	"github.com/sparkwing-dev/sparkwing/internal/paths"
)

func mkdirCache(dir string) error {
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		return nil
	}
	if !underSparkwingHome(dir) {
		return err
	}
	return fmt.Errorf("%w\n  sparkwing holds this cache under its home directory"+
		" (SPARKWING_HOME, or ~/.sparkwing by default); make that directory writable."+
		" Pointing SPARKWING_HOME elsewhere also moves the local controller and its runs", err)
}

// safety: callers hand bincache a destination it does not choose, and some of those
// sit in the consumer's own checkout, where SPARKWING_HOME moves nothing.
func underSparkwingHome(dir string) bool {
	home, err := paths.DefaultPaths()
	if err != nil || home.Root == "" {
		return false
	}
	rel, err := filepath.Rel(home.Root, dir)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func SparkwingHome() string {
	p, err := paths.DefaultPaths()
	if err != nil {
		return ".sparkwing"
	}
	return p.Root
}

var errMissingGoSum = errors.New("missing go.sum entries")

type compileError struct {
	Output []byte
	Err    error
}

func (e *compileError) Error() string { return fmt.Sprintf("compile .sparkwing/: %v", e.Err) }
func (e *compileError) Unwrap() error { return e.Err }

func CompileOutput(err error) ([]byte, bool) {
	var failure *compileError
	if !errors.As(err, &failure) {
		return nil, false
	}
	return failure.Output, true
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (lb *lockedBuffer) Write(p []byte) (int, error) {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	return lb.buf.Write(p)
}

func (lb *lockedBuffer) String() string {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	return lb.buf.String()
}

func (lb *lockedBuffer) Bytes() []byte {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	return append([]byte(nil), lb.buf.Bytes()...)
}

var pipelineBuildFlags = []string{"-trimpath", "-buildvcs=false", "-ldflags", "-s -w"}

type CompileOptions struct {
	Environment []string
	Diagnostics io.Writer
	// Built, when set, is called once after a successful compile, with the compile's CGO_ENABLED value and a reader of the new program's build ID.
	Built func(cgo string, buildID func() ([]byte, error))
}

func pipelineBuildEnvironment(env []string) []string {
	if value, _ := gotoolchain.LookupEnv(env, "CGO_ENABLED"); value != "" || env == nil {
		return env
	}
	return append(append([]string(nil), env...), "CGO_ENABLED=0")
}

func CompilePipeline(ctx context.Context, sparkwingDir, dest string, options CompileOptions) error {
	if options.Environment == nil || options.Diagnostics == nil {
		return errors.New("pipeline compilation requires a captured environment and diagnostic writer")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	options.Environment = pipelineBuildEnvironment(options.Environment)
	tool, err := gotoolchain.Executable(options.Environment)
	if err != nil {
		return fmt.Errorf(
			"go toolchain not on PATH: sparkwing compiles .sparkwing/ via `go build`.\n" +
				"  Install Go 1.26+ from https://go.dev/dl/ and re-run",
		)
	}
	if err := mkdirCache(filepath.Dir(dest)); err != nil {
		return err
	}

	args := append([]string{"build"}, pipelineBuildFlags...)
	var noticeErr error
	ctx = gotoolchain.WithSession(ctx, options.Environment, func(message string) {
		_, err := fmt.Fprintln(options.Diagnostics, message)
		noticeErr = errors.Join(noticeErr, err)
	})
	env, err := gotoolchain.BuildEnv(ctx, sparkwingDir, options.Environment, EffectiveOverlay(sparkwingDir, options.Environment))
	if err := errors.Join(err, noticeErr); err != nil {
		return err
	}
	overlay := overlayModfilePath(sparkwingDir)
	work, workPresent := goWorkInScope(sparkwingDir, env)
	switch {
	case workPresent && !goWorkCovers(work, sparkwingDir):
		if _, err := fmt.Fprintf(options.Diagnostics,
			"warning: %s does not include this .sparkwing module; ignoring it. "+
				"A sparkwing project builds as a self-contained module, not nested "+
				"inside another Go workspace; add it to the go.work `use` list to "+
				"link it deliberately.\n",
			work,
		); err != nil {
			return err
		}
		env = withGoworkOff(env)
		if overlay != "" {
			args = append(args, "-modfile="+overlay)
		}
	case workPresent:
		if overlay != "" {
			if _, err := fmt.Fprintf(options.Diagnostics,
				"warning: %s in effect; skipping sparks resolution. "+
					"Modules resolve from go.mod + workspace, not .resolved.mod. "+
					"To use local copies of sparks libs too, add them to go.work.\n",
				work,
			); err != nil {
				return err
			}
		}
	case overlay != "":
		args = append(args, "-modfile="+overlay)
	}
	args = append(args, "-o", dest, ".")
	cmd := procenv.ControlCommand(env, tool, args...)
	cmd.Dir = sparkwingDir
	var captured lockedBuffer
	cmd.Stdout = io.MultiWriter(options.Diagnostics, &captured)
	cmd.Stderr = cmd.Stdout

	if err := gotoolchain.Run(ctx, cmd); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return err
		}
		if strings.Contains(captured.String(), "missing go.sum entry") {
			return errMissingGoSum
		}
		if explanation := gotoolchain.ExplainOutput(ctx, captured.String(), env); explanation != nil {
			return &compileError{Output: []byte(explanation.Error()), Err: explanation}
		}
		return &compileError{Output: captured.Bytes(), Err: err}
	}
	if options.Built != nil {
		cgo, _ := gotoolchain.LookupEnv(env, "CGO_ENABLED")
		options.Built(cgo, func() ([]byte, error) {
			id := procenv.ControlCommand(env, tool, "tool", "buildid", dest)
			id.Dir = sparkwingDir
			var stdout, stderr bytes.Buffer
			id.Stdout, id.Stderr = &stdout, &stderr
			if err := gotoolchain.Run(ctx, id); err != nil {
				line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
				return nil, fmt.Errorf("%s: %w", line, err)
			}
			return stdout.Bytes(), nil
		})
	}
	return nil
}

func overlayModfilePath(sparkwingDir string) string {
	p := filepath.Join(sparkwingDir, ".resolved.mod")
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return p
}

func goWorkInScope(sparkwingDir string, environment []string) (string, bool) {
	value, _ := gotoolchain.LookupEnv(environment, "GOWORK")
	switch env := value; env {
	case "off":
		return "", false
	case "":
	default:
		if fi, err := os.Stat(env); err == nil && fi.Mode().IsRegular() {
			return env, true
		}
		return "", false
	}
	dir := sparkwingDir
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

func goWorkCovers(workPath, moduleDir string) bool {
	raw, err := os.ReadFile(workPath)
	if err != nil {
		return false
	}
	wf, err := modfile.ParseWork(workPath, raw, nil)
	if err != nil {
		return false
	}
	absModule, err := filepath.Abs(moduleDir)
	if err != nil {
		return false
	}
	workDir := filepath.Dir(workPath)
	for _, u := range wf.Use {
		p := u.Path
		if !filepath.IsAbs(p) {
			p = filepath.Join(workDir, p)
		}
		ap, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		if filepath.Clean(ap) == filepath.Clean(absModule) {
			return true
		}
	}
	return false
}

func withGoworkOff(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if strings.HasPrefix(e, "GOWORK=") {
			continue
		}
		out = append(out, e)
	}
	return append(out, "GOWORK=off")
}

func EffectiveOverlay(dir string, env []string) string {
	work, present := goWorkInScope(dir, env)
	if present && goWorkCovers(work, dir) {
		return ""
	}
	return overlayModfilePath(dir)
}
