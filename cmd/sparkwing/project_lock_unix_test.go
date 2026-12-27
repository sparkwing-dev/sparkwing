//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/gitenv/testgit"
)

// safety: a plain flock on the directory stands in for another sparkwing process, so
// the test fails if the command locks anything else or nothing.
func holdProject(t *testing.T, root string) (release func()) {
	t.Helper()
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_UN); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPipelineNewWaitsForAnotherProjectEditor(t *testing.T) {
	root := t.TempDir()
	sparkwingDir := filepath.Join(root, ".sparkwing")
	writeProjectFixture(t, sparkwingDir, goProjectFixture("pipelines: []\n"))
	writeProjectFixture(t, sparkwingDir, map[string]string{"main.go": "package main\n"})
	git := func(args ...string) string {
		t.Helper()
		out, err := testgit.Command("git", append([]string{"-C", root, "-c", "commit.gpgSign=false", "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git("init", "--quiet")
	git("add", "-A")
	git("commit", "--quiet", "-m", "fixture")
	release := holdProject(t, root)

	// safety: far longer than one scaffold, so only a command stuck for good reaches it.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "pipeline", "new", "--pipeline", "waiter", "-o", "plain")
	command.Dir = root
	command.Env = append(os.Environ(), "PATH="+t.TempDir())
	stderr, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stderr)
	waited := false
	for !waited && lines.Scan() {
		waited = strings.Contains(lines.Text(), "waiting for another sparkwing command")
	}
	if !waited {
		t.Fatalf("pipeline new did not wait for the editor holding the project: %v", command.Wait())
	}
	if status := git("status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Errorf("the project changed while another editor held it:\n%s", status)
	}
	release()
	rest, err := io.ReadAll(stderr)
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("pipeline new after the wait: %v\n%s", err, rest)
	}
	status := strings.Split(strings.TrimSuffix(git("status", "--porcelain", "--untracked-files=all"), "\n"), "\n")
	slices.Sort(status)
	want := []string{" M .sparkwing/sparkwing.yaml", "?? .sparkwing/.gitignore", "?? .sparkwing/jobs/waiter.go"}
	if !slices.Equal(status, want) {
		t.Errorf("git status = %q, want %q", status, want)
	}
}

func TestPipelineNewEditsTheProjectItLocked(t *testing.T) {
	outer := t.TempDir()
	inner := filepath.Join(outer, "inner")
	if err := os.Mkdir(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	release := holdProject(t, inner)

	// safety: far longer than one scaffold, so only a command stuck for good reaches it.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "pipeline", "new", "--pipeline", "nested", "-o", "plain")
	command.Dir = inner
	command.Env = append(os.Environ(), "PATH="+t.TempDir())
	stderr, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stderr)
	waited := false
	for !waited && lines.Scan() {
		waited = strings.Contains(lines.Text(), "waiting for another sparkwing command")
	}
	if !waited {
		t.Fatalf("pipeline new did not wait for the editor holding the project: %v", command.Wait())
	}
	enclosing := goProjectFixture("pipelines: []\n")
	enclosing["main.go"] = "package main\n"
	writeProjectFixture(t, filepath.Join(outer, ".sparkwing"), enclosing)
	release()
	rest, err := io.ReadAll(stderr)
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("pipeline new after the wait: %v\n%s", err, rest)
	}
	for dir, want := range map[string]bool{inner: true, outer: false} {
		body, err := os.ReadFile(filepath.Join(dir, ".sparkwing", "sparkwing.yaml"))
		if err != nil || strings.Contains(string(body), "name: nested") != want {
			t.Errorf("registry under %s = %q, %v; want the pipeline there: %v", dir, body, err, want)
		}
	}
}

func TestPipelineNewWorksWithoutAUsableHome(t *testing.T) {
	readOnly := func(t *testing.T, path string, mode os.FileMode) string {
		t.Helper()
		if os.Geteuid() == 0 {
			t.Skip("root ignores directory permissions")
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
		return path
	}
	cases := []struct {
		name string
		env  func(t *testing.T, root string) []string
	}{
		{"read-only home", func(t *testing.T, _ string) []string { return []string{"HOME=" + readOnly(t, t.TempDir(), 0o555)} }},
		{"no home", func(*testing.T, string) []string { return nil }},
		{"home is not a directory", func(*testing.T, string) []string { return []string{"HOME=/dev/null"} }},
		{"symlinked config directory", func(t *testing.T, _ string) []string {
			home := t.TempDir()
			if err := os.Mkdir(filepath.Join(home, ".config"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), filepath.Join(home, ".config", "sparkwing")); err != nil {
				t.Fatal(err)
			}
			return []string{"HOME=" + home}
		}},
		{"unreadable project root", func(t *testing.T, root string) []string {
			readOnly(t, root, 0o333)
			return []string{"HOME=" + t.TempDir()}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sparkwingDir := filepath.Join(root, ".sparkwing")
			writeProjectFixture(t, sparkwingDir, goProjectFixture("pipelines: []\n"))
			env := slices.DeleteFunc(os.Environ(), func(variable string) bool {
				name, _, _ := strings.Cut(variable, "=")
				return slices.Contains([]string{"HOME", "XDG_CONFIG_HOME", "SPARKWING_HOME", "SPARKWING_CONFIG", "PATH"}, name)
			})
			command := exec.CommandContext(t.Context(), os.Args[0], "pipeline", "new", "--pipeline", "homeless", "-o", "plain")
			command.Dir = root
			command.Env = append(append(env, "PATH="+t.TempDir()), tc.env(t, root)...)
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("pipeline new: %v\n%s", err, out)
			}
			body, err := os.ReadFile(filepath.Join(sparkwingDir, "sparkwing.yaml"))
			if err != nil || !strings.Contains(string(body), "name: homeless") {
				t.Errorf("registry = %q, %v; want the pipeline registered", body, err)
			}
		})
	}
}

// safety: the fake tool stops inside the call that edits the module files, so the lock is judged while they change.
func requireProjectHeldDuring(t *testing.T, root, tool, call string, run func() error) {
	t.Helper()
	bin, pipes := t.TempDir(), t.TempDir()
	open := func(name string) *os.File {
		t.Helper()
		path := filepath.Join(pipes, name)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		// safety: opening a pipe for both directions does not wait for its other end.
		pipe, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pipe.Close() })
		return pipe
	}
	started, resume := open("started"), open("resume")
	script := "#!/bin/sh\ncase \"$1\" in\n  " + call + ") echo started > '" + started.Name() + "'; read -r _ < '" + resume.Name() + "';;\n  env) exit 1;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	done := make(chan error, 1)
	go func() { done <- run() }()
	if _, err := bufio.NewReader(started).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("locking the project while %s edits it = %v, want it held", tool, err)
	}
	if _, err := resume.WriteString("resume\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPipelineNewHoldsTheProjectWhileItResolvesDependencies(t *testing.T) {
	cases := []struct{ template, tool, call string }{{"minimal", "go", "mod"}, {"typescript", "npm", "install"}}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			root := t.TempDir()
			requireProjectHeldDuring(t, root, tc.tool, tc.call, func() error {
				command := exec.CommandContext(t.Context(), os.Args[0], "pipeline", "new", "--pipeline", "resolver", "--template", tc.template, "-o", "plain")
				command.Dir = root
				if out, err := command.CombinedOutput(); err != nil {
					return fmt.Errorf("pipeline new: %w\n%s", err, out)
				}
				return nil
			})
		})
	}
}

func TestInterruptedProjectCommandLeavesNoToolEditingTheProject(t *testing.T) {
	newPipeline := func(template string) []string {
		return []string{"pipeline", "new", "--pipeline", "stopped", "--template", template, "-o", "plain"}
	}
	cases := []struct {
		name, tool, call string
		args             []string
	}{
		{"pipeline new, go", "go", "mod tidy", newPipeline("minimal")},
		{"pipeline new, npm", "npm", "install --package-lock-only", newPipeline("typescript")},
		{"sparks inflate", "go", "mod tidy", []string{"pipeline", "sparks", "inflate", "--library", "example.com/dep", "-o", "plain"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, bin, module, alive := t.TempDir(), t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "alive")
			if tc.name == "sparks inflate" {
				writeProjectFixture(t, filepath.Join(root, ".sparkwing"), goProjectFixture("pipelines: []\n"))
			}
			writeProjectFixture(t, module, map[string]string{"go.mod": "module example.com/dep\n"})
			if err := syscall.Mkfifo(alive, 0o600); err != nil {
				t.Fatal(err)
			}
			reader, err := syscall.Open(alive, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = syscall.Close(reader) }()
			// safety: the tool's child holds the pipe open for as long as it lives, and outlives a kill of the tool alone.
			script := "#!/bin/sh\ncase \"$1 $2\" in\n  '" + tc.call + "') exec 3>'" + alive + "'; /bin/sleep 60 >/dev/null 2>&1 & echo started >&3; wait;;\n" +
				"  'mod download') echo '{\"Version\":\"v1.0.0\",\"Dir\":\"" + module + "\"}';;\n  *) exit 1;;\nesac\n"
			if err := os.WriteFile(filepath.Join(bin, tc.tool), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			// safety: far longer than one command, so only one that ignores the interrupt reaches it.
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], tc.args...)
			command.Dir = root
			command.Env = append(os.Environ(), "PATH="+bin)
			var output bytes.Buffer
			command.Stdout, command.Stderr = &output, &output
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- command.Wait() }()
			message := make([]byte, len("started\n"))
			for n := 0; n <= 0; {
				select {
				case err := <-exited:
					t.Fatalf("%v finished before it resolved dependencies: %v\n%s", tc.args, err, &output)
				default:
					n, _ = syscall.Read(reader, message)
					runtime.Gosched()
				}
			}

			if err := command.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			err = <-exited

			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
				t.Errorf("%v = %v, want it ended by the interrupt\n%s", tc.args, err, &output)
			}
			if n, err := syscall.Read(reader, message); n != 0 || err != nil {
				t.Errorf("reading the pipe the child of %s holds = %d, %v; want its end, because no child is left", tc.tool, n, err)
			}
		})
	}
}
