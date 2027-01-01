//go:build unix

package acceptance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/gitenv/testgit"
)

// safety: the one place that names the outcome run status gives a job whose earlier result stood in for its body.
const reusedOutcome = "memoized"

// TestJobReuse states when a job's earlier result may stand in for running the job. Each scenario
// drives a built CLI and its own controller through real pipelines in a fixture repository, and
// reads only what a user sees: which bodies ran, each job's outcome, and what the run reports.
// The pipelines declare reuse in one helper of testdata/jobreuse/main.go. A scenario holding a
// bug: note fails on main today; the others pin what already holds.
func TestJobReuse(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI and compiles real pipelines")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "sparkwing")
	build := exec.CommandContext(t.Context(), "go", "build", "-p", "1", "-o", cli, "./cmd/sparkwing")
	build.Dir, build.Env = root, append(os.Environ(), "GOWORK=auto", "GOMAXPROCS=2")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, output)
	}
	for _, scenario := range []struct {
		name string
		run  func(*reuseFixture)
	}{
		{"an identical second run reuses the result and says so", reuseIdenticalRun},
		{"changed pipeline code at the same commit runs the job", reuseChangedPipelineCode},
		{"a branch with changed pipeline code does not borrow the default branch's result", reuseBranchChangedPipelineCode},
		{"different arguments run the job", reuseDifferentArguments},
		{"a different upstream output runs the job that consumes it", reuseDifferentUpstreamOutput},
		{"a result read while another job changed the tree is not reused", reuseTreeChangedByAnotherJob},
		{"a body that changes its own input leaves nothing to reuse for the input it started from", reuseBodyChangesItsInput},
		{"turning reuse off neither reads nor saves", reuseTurnedOff},
		{"a step a predicate skipped runs once the predicate no longer skips", reuseSkippedStep},
		{"retrying failed jobs runs a job whose upstream output changed", reuseRetryChangedUpstream},
		{"retrying failed jobs runs an on-failure job again when its job fails again", reuseRetryOnFailure},
		{"a plain local run at the same commit is not accepted as proof", reuseLocalRunIsNoProof},
		{"uncommitted changes run the job and the run says why", reuseUncommittedChanges},
		{"a different author value runs the job", reuseDifferentAuthorValue},
	} {
		t.Run(scenario.name, func(t *testing.T) { scenario.run(newReuseFixture(t, root, cli)) })
	}
}

func reuseIdenticalRun(f *reuseFixture) {
	f.commit("fixture")
	f.run("check").passed()
	f.bodies("the first run", "check first")
	second := f.run("check")
	second.passed()
	f.bodies("an identical second run", "check first")
	if outcome := second.outcome("check"); outcome != reusedOutcome {
		f.t.Fatalf("the second run did not say the result was reused: job outcome %q, want %q\n%s", outcome, reusedOutcome, second.report)
	}
}

func reuseChangedPipelineCode(f *reuseFixture) {
	f.pipelineBranch("tools")
	f.run("check", "--pipeline-ref", "tools").passed()
	f.bodies("the passing pipeline code", "check first")
	f.changePipelineBranch("tools")
	changed := f.run("check", "--pipeline-ref", "tools")
	// bug: on main the changed job is not run; the run passes on the result of the code it replaced.
	f.bodies("pipeline code changed to fail, at the same commit and author value", "check first", "check changed")
	changed.failed()
}

func reuseBranchChangedPipelineCode(f *reuseFixture) {
	f.pipelineBranch("tools")
	origin := filepath.Join(filepath.Dir(f.repo), "origin.git")
	f.git("init", "-q", "--bare", "-b", "main", origin)
	f.git("-C", f.repo, "remote", "add", "origin", origin)
	f.git("-C", f.repo, "push", "-q", "origin", "main")
	f.git("-C", f.repo, "remote", "set-head", "origin", "main")
	f.run("check", "--pipeline-ref", "tools").passed()
	f.bodies("the default branch's passing run", "check first")
	f.changePipelineBranch("tools")
	f.git("-C", f.repo, "checkout", "-q", "-b", "feature")
	changed := f.run("check", "--pipeline-ref", "tools")
	// bug: on main the branch's run passes on the default branch's result of the code it replaced.
	f.bodies("a branch whose pipeline code now fails, where only the default branch passed", "check first", "check changed")
	changed.failed()
}

func reuseDifferentArguments(f *reuseFixture) {
	f.commit("fixture")
	f.run("check", "--", "--target", "staging").passed()
	f.run("check", "--", "--target", "production").passed()
	// bug: on main the second run reuses the result of the run that was given another argument.
	f.bodies("runs given --target staging, then --target production", "check first", "check first")
}

func reuseDifferentUpstreamOutput(f *reuseFixture) {
	f.commit("fixture")
	f.set("produce", "one")
	f.run("chain").passed()
	f.set("produce", "two")
	f.run("chain").passed()
	// bug: on main the consuming job is not run for the new upstream output.
	f.bodies("an upstream output of one, then two", "produce one", "consume one", "produce two", "consume two")
}

// safety: the two jobs order themselves through named pipes this test holds open, so the reader
// reads the tracked file only while the other job has it changed, with no sleep or poll.
func reuseTreeChangedByAnotherJob(f *reuseFixture) {
	f.commit("fixture")
	for _, name := range []string{"changed", "read"} {
		path := filepath.Join(f.outside, name)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			f.t.Fatal(err)
		}
		pipe, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			f.t.Fatal(err)
		}
		f.t.Cleanup(func() { _ = pipe.Close() })
	}
	f.set("change", "yes")
	f.run("shared-tree", "--workers", "2").passed()
	if status := f.git("-C", f.repo, "status", "--porcelain"); status != "" {
		f.t.Fatalf("the changing job did not restore the checkout:\n%s", status)
	}
	first := f.ran()
	if len(first) != 1 {
		f.t.Fatalf("the reading job ran %d times in the first run: %q", len(first), first)
	}
	f.set("change", "no")
	f.run("shared-tree", "--workers", "2").passed()
	if first[0] == "read committed" {
		f.t.Log("the reading job saw the committed file although another job had changed the checkout, so its result may be reused")
		return
	}
	// bug: on main the result computed from the other job's temporary change is reused for the commit.
	f.bodies("a reading job that saw another job's temporary change, then a run of the unchanged commit", first[0], "read committed")
}

func reuseBodyChangesItsInput(f *reuseFixture) {
	f.commit("fixture")
	f.run("self-change").passed()
	f.bodies("the first run", "generate from committed")
	f.git("-C", f.repo, "checkout", "-q", "--", "data.txt")
	f.run("self-change").passed()
	// bug: on main the result is saved for the input the body started from, though the body changed it.
	f.bodies("a body that changed its own input, then a run with the input restored", "generate from committed", "generate from committed")
}

func reuseTurnedOff(f *reuseFixture) {
	f.commit("fixture")
	f.run("check").passed()
	f.run("check", "--no-memo").passed()
	if got, want := f.ran(), []string{"check first", "check first"}; !slices.Equal(got, want) {
		f.t.Errorf("a run with reuse turned off did not run a job whose result was saved: bodies %q, want %q", got, want)
	}
	f.run("check-again", "--no-memo").passed()
	f.run("check-again").passed()
	// bug: on main a run with reuse turned off still saves, and the next run reuses what it saved.
	if got, want := f.ran()[2:], []string{"check-again first", "check-again first"}; !slices.Equal(got, want) {
		f.t.Errorf("a normal run reused what a run with reuse turned off produced: bodies %q, want %q", got, want)
	}
}

func reuseSkippedStep(f *reuseFixture) {
	f.commit("fixture")
	f.set("publish", "skip")
	f.run("steps").passed()
	f.bodies("a run whose predicate skipped the publish step", "build")
	f.set("publish", "run")
	f.run("steps").passed()
	// bug: on main the job that skipped its publish step is reused, so the step never runs.
	if ran := f.ran(); !slices.Contains(ran, "publish") {
		f.t.Fatalf("the publish step did not run once its predicate no longer skipped it: bodies %q", ran)
	}
}

func reuseRetryChangedUpstream(f *reuseFixture) {
	f.commit("fixture")
	f.set("produce", "fail")
	source := f.run("relay")
	source.failed()
	f.bodies("a run whose upstream failed and whose consumer found no output", "produce fail", "consume nothing")
	f.set("produce", "two")
	retry := f.retryFailed(source)
	retry.passed()
	// bug: on main the consumer's result from the failed upstream is copied into the retry.
	f.bodies("a retry of the failed jobs in which the upstream now produces two", "produce fail", "consume nothing", "produce two", "consume two")
}

func reuseRetryOnFailure(f *reuseFixture) {
	f.commit("fixture")
	source := f.run("guarded")
	source.failed()
	f.bodies("a run whose deploy failed", "deploy", "rollback")
	f.retryFailed(source).failed()
	// bug: on main the earlier rollback is copied as a success though the deploy it guards failed again.
	f.bodies("a retry of the failed jobs in which deploy fails again", "deploy", "rollback", "deploy", "rollback")
}

func reuseLocalRunIsNoProof(f *reuseFixture) {
	f.commit("fixture")
	f.set("produce", "one")
	f.run("gate").passed()
	f.run("reader").passed()
	f.bodies("a reader asking for a proven run at its commit after a plain local run", "produce one", "proof found=false")
}

func reuseUncommittedChanges(f *reuseFixture) {
	f.commit("fixture")
	f.write(filepath.Join(f.repo, "data.txt"), "edited and not committed\n")
	f.run("check").passed()
	second := f.run("check")
	second.passed()
	// bug: on main the second run reuses a result from a checkout whose content no commit names.
	f.bodies("two runs of a checkout with uncommitted changes", "check first", "check first")
	if !strings.Contains(second.report, "uncommitted changes") {
		f.t.Fatalf("the run did not say that uncommitted changes kept it from reusing the result:\n%s", second.report)
	}
}

func reuseDifferentAuthorValue(f *reuseFixture) {
	f.commit("fixture")
	f.set("author-value", "one")
	f.run("check").passed()
	f.set("author-value", "two")
	f.run("check").passed()
	f.bodies("an author value of one, then two", "check first", "check first")
}

type reuseFixture struct {
	t                        *testing.T
	ctx                      context.Context
	cli, root, repo, outside string
	env                      []string
}

// safety: every home, config and cache directory is private to the scenario, and the service
// manager commands on its PATH are fakes, so no run reaches the developer's store or services.
func newReuseFixture(t *testing.T, root, cli string) *reuseFixture {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	f := &reuseFixture{t: t, ctx: ctx, cli: cli, root: root, repo: filepath.Join(dir, "repo"), outside: filepath.Join(dir, "outside")}
	managers := filepath.Join(dir, "managers")
	for _, path := range []string{filepath.Join(f.repo, ".sparkwing"), f.outside, managers} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"systemctl", "systemd-run", "launchctl"} {
		f.writeMode(filepath.Join(managers, name), "#!/bin/sh\necho 'Failed to connect to bus: No such file or directory' >&2\nexit 1\n", 0o700)
	}
	output, err := exec.CommandContext(ctx, "go", "env", "GOROOT", "GOCACHE", "GOMODCACHE", "GOPATH").Output()
	if err != nil {
		t.Fatal(err)
	}
	tools := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(tools) != 4 {
		t.Fatalf("go env: expected four lines, got %d", len(tools))
	}
	for _, name := range []string{"TMPDIR", "GOFLAGS", "GOPROXY", "GOTOOLCHAIN", "GOSUMDB", "GONOSUMDB", "GOPRIVATE"} {
		if value, ok := os.LookupEnv(name); ok {
			f.env = append(f.env, name+"="+value)
		}
	}
	config := filepath.Join(dir, "config.yaml")
	f.write(config, "dashboard: {address: '127.0.0.1:0'}\nadmission: {budget: ignore-external}\n")
	f.env = append(f.env,
		"PATH="+strings.Join([]string{managers, filepath.Join(tools[0], "bin"), os.Getenv("PATH")}, string(os.PathListSeparator)),
		"GOCACHE="+tools[1], "GOMODCACHE="+tools[2], "GOPATH="+tools[3], "GOWORK=off", "GOMAXPROCS=2",
		"HOME="+filepath.Join(dir, "home"), "XDG_CONFIG_HOME="+filepath.Join(dir, "config"), "XDG_CACHE_HOME="+filepath.Join(dir, "cache"),
		"SPARKWING_HOME="+filepath.Join(dir, "state"), "SPARKWING_CONFIG="+config, "SPARKWING_SECRETS_KEY_FILE="+filepath.Join(dir, "key"))
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(stop, f.cli, "daemon", "stop", "--force", "-o", "json")
		command.Env, command.Dir = f.env, f.repo
		if output, err := command.CombinedOutput(); err != nil {
			t.Errorf("stop the scenario's controller: %v: %s", err, output)
		}
	})

	pipeline := filepath.Join(f.repo, ".sparkwing")
	source, err := os.ReadFile(filepath.Join(root, "tests", "acceptance", "testdata", "jobreuse", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(pipeline, "main.go"), string(source))
	sdk := filepath.Join(root, "sparkwing")
	module, err := os.ReadFile(filepath.Join(sdk, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(sdk, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	const sdkModule = "github.com/sparkwing-dev/sparkwing/sparkwing"
	f.write(filepath.Join(pipeline, "go.mod"), strings.Replace(string(module), "module "+sdkModule, "module jobreuse", 1)+
		fmt.Sprintf("\nrequire %s v0.0.0\n\nreplace %s => %s\n", sdkModule, sdkModule, strconv.Quote(sdk)))
	f.write(filepath.Join(pipeline, "go.sum"), string(sums))
	var entries strings.Builder
	entries.WriteString("pipelines:\n")
	for _, name := range []string{"check", "check-again", "chain", "relay", "steps", "guarded", "shared-tree", "self-change", "gate", "reader"} {
		fmt.Fprintf(&entries, "  - {name: %s, entrypoint: %s}\n", name, name)
	}
	f.write(filepath.Join(pipeline, "sparkwing.yaml"), entries.String())
	f.settings("first", false)
	f.write(filepath.Join(f.repo, "data.txt"), "committed\n")
	f.git("-C", f.repo, "init", "-q", "-b", "main")
	return f
}

func (f *reuseFixture) write(path, body string) { f.t.Helper(); f.writeMode(path, body, 0o600) }

func (f *reuseFixture) writeMode(path, body string, mode os.FileMode) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *reuseFixture) settings(variant string, failing bool) {
	f.t.Helper()
	source := fmt.Sprintf("package main\n\nconst (\n\toutside = %s\n\tvariant = %s\n)\n", strconv.Quote(f.outside), strconv.Quote(variant))
	if failing {
		source += "\nfunc init() { checkResult = errChanged }\n"
	}
	f.write(filepath.Join(f.repo, ".sparkwing", "settings.go"), source)
}

func (f *reuseFixture) set(name, value string) {
	f.t.Helper()
	f.write(filepath.Join(f.outside, name), value+"\n")
}

func (f *reuseFixture) git(args ...string) string {
	f.t.Helper()
	command := testgit.CommandContext(f.ctx, "git", append([]string{"-c", "user.name=Acceptance", "-c", "user.email=acceptance@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

func (f *reuseFixture) commit(message string) {
	f.t.Helper()
	f.git("-C", f.repo, "add", ".")
	f.git("-C", f.repo, "commit", "--no-verify", "-qm", message)
}

// safety: the pipeline a run loads lives on its own branch so its code can change while the
// commit the run executes, on the checked-out branch, stays the same.
func (f *reuseFixture) pipelineBranch(name string) {
	f.t.Helper()
	f.commit("fixture")
	f.git("-C", f.repo, "branch", name)
}

func (f *reuseFixture) changePipelineBranch(name string) {
	f.t.Helper()
	executed := f.git("-C", f.repo, "rev-parse", "HEAD")
	f.git("-C", f.repo, "checkout", "-q", name)
	f.settings("changed", true)
	f.commit("the check now fails")
	f.git("-C", f.repo, "checkout", "-q", "main")
	if head := f.git("-C", f.repo, "rev-parse", "HEAD"); head != executed {
		f.t.Fatalf("the executed commit moved from %s to %s", executed, head)
	}
}

func (f *reuseFixture) ran() []string {
	f.t.Helper()
	body, err := os.ReadFile(filepath.Join(f.outside, "ran"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatal(err)
	}
	if len(body) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(body)), "\n")
}

func (f *reuseFixture) bodies(after string, want ...string) {
	f.t.Helper()
	if got := f.ran(); !slices.Equal(got, want) {
		f.t.Fatalf("after %s the bodies that ran were %q, want %q", after, got, want)
	}
}

func (f *reuseFixture) sparkwing(args ...string) (string, error) {
	f.t.Helper()
	command := exec.CommandContext(f.ctx, f.cli, args...)
	command.Env, command.Dir = f.env, f.repo
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		f.t.Fatalf("sparkwing %s: %v\n%s", strings.Join(args, " "), err, output.String())
	}
	return output.String(), err
}

type reuseRun struct {
	f      *reuseFixture
	id     string
	status string
	report string
	jobs   map[string]string
}

func (f *reuseFixture) run(pipeline string, args ...string) reuseRun {
	f.t.Helper()
	handle := filepath.Join(f.t.TempDir(), "handle")
	flags, arguments := args, []string(nil)
	if i := slices.Index(args, "--"); i >= 0 {
		flags, arguments = args[:i], args[i:]
	}
	command := slices.Concat([]string{"run", pipeline, "--no-update", "-o", "plain", "--run-handle-file", handle}, flags, arguments)
	output, _ := f.sparkwing(command...)
	body, err := os.ReadFile(handle)
	if err != nil {
		f.t.Fatalf("sparkwing %s started no run: %v\n%s", strings.Join(command, " "), err, output)
	}
	var started struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(body, &started); err != nil || started.RunID == "" {
		f.t.Fatalf("run handle %q: %v", body, err)
	}
	return f.observe(started.RunID, "$ sparkwing "+strings.Join(command, " ")+"\n"+output)
}

func (f *reuseFixture) retryFailed(source reuseRun) reuseRun {
	f.t.Helper()
	output, err := f.sparkwing("runs", "retry", "--run", source.id, "--failed", "--agent", "none", "-o", "json")
	var receipt struct {
		RunID string `json:"run_id"`
	}
	if err != nil || json.Unmarshal([]byte(output), &receipt) != nil || receipt.RunID == "" {
		f.t.Fatalf("retry the failed jobs of run %s: %v\n%s", source.id, err, output)
	}
	followed, _ := f.sparkwing("runs", "status", "--run", receipt.RunID, "--follow", "--timeout", "2m", "--poll", "250ms", "-o", "plain")
	return f.observe(receipt.RunID, "$ sparkwing runs retry --failed\n"+output+followed)
}

func (f *reuseFixture) observe(id, output string) reuseRun {
	f.t.Helper()
	status, _ := f.sparkwing("runs", "status", "--run", id, "-o", "json")
	logs, _ := f.sparkwing("runs", "logs", "--run", id, "-o", "plain")
	var detail struct {
		Status string `json:"status"`
		Jobs   []struct {
			ID      string `json:"id"`
			Outcome string `json:"outcome"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(status), &detail); err != nil {
		f.t.Fatalf("status of run %s: %v\n%s", id, err, status)
	}
	run := reuseRun{f: f, id: id, status: detail.Status, jobs: map[string]string{}, report: output + "\n$ sparkwing runs status\n" + status + "\n$ sparkwing runs logs\n" + logs}
	for _, job := range detail.Jobs {
		run.jobs[job.ID] = job.Outcome
	}
	return run
}

func (r reuseRun) outcome(job string) string { return r.jobs[job] }

func (r reuseRun) passed() {
	r.f.t.Helper()
	if r.status != "success" {
		r.f.t.Fatalf("run %s ended %q, want success\n%s", r.id, r.status, r.report)
	}
}

func (r reuseRun) failed() {
	r.f.t.Helper()
	if r.status != "failed" {
		r.f.t.Fatalf("run %s ended %q, want failed\n%s", r.id, r.status, r.report)
	}
}
