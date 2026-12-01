package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sparkwing-dev/sparkwing/pkg/docs"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

// Land checks a branch, runs source policy and review side by side, then the
// rest of the gate, and pushes the commit both passed to main,
// merging origin/main into it first when main moved.
type Land struct{ sparkwing.Base }

func (Land) Secrets() any { return &reviewSecrets{} }

// LandArgs supplies the local review inputs.
type LandArgs struct {
	Queued        bool   `flag:"queued" desc:"Queue through main's bin/queue-land.sh: merge main, policy and fast checks, review alongside affected Go tests, then push the unchanged commit."`
	QueuedMain    string `flag:"queued-main" desc:"Exact main SHA supplied by the trusted queue submission script. Must match origin/main at execution."`
	PrePushReview bool   `flag:"pre-push-review" desc:"Run pre-push's fast checks alongside review in one fail-fast job; ordinary land's Gate covers the affected tests."`
	ReviewArgs
}

func (Land) ShortHelp() string {
	return "Land the current branch: source policy and review in parallel, then gate and push HEAD to main, merging origin/main first when it moved"
}

func (Land) Help() string {
	return "Run policy, gate, review and push on owned hardware. " +
		"For ordinary Land, fetch origin/main and pass --pipeline-ref <fetched-main-SHA> so the candidate does not define its own gate. " +
		"All lands share one serial run slot. Extract bin/queue-land.sh from freshly fetched origin/main and run that copy against the candidate with --brief 'Short intent' (see DELIVERY.md). The script verifies itself against fetched main and pins the pipeline definition to that SHA. With --queued, require that --queued-main still matches origin/main, merge it before checks, then run policy and fast pre-push checks against the merged checkout. After both pass and release their reservations, run review alongside the shared affected short and critical Go tests in one fail-fast job. A review or test failure cancels its sibling and refuses the land. Push only the unchanged commit whose policy, fast checks, review and tests passed. The queued push proves fast-forward ancestry, atomically leases the planned main SHA, and refuses already-at-target results. Track the run ID in the dashboard or runs status --follow. A failed entry releases the slot for the next. " +
		"Refuses a dirty checkout, a detached HEAD, main itself, a CHANGELOG.md that repeats a ### heading within a release, and a branch whose merge with origin/main (after fetching it) conflicts, " +
		"naming the command that fixes each. Then runs the gate's policy job (the cheap source-policy checks) alongside the review " +
		"(the same job as `sparkwing run review`, which reads .review.yaml and takes --brief and --skip). " +
		"Once policy passes, the rest of the gate (the same jobs as `sparkwing run gate`) starts while review continues. " +
		"The review always runs, whatever the change's size or paths. When both pass and the review record's tree is HEAD's tree with result pass, " +
		"the land job re-checks that HEAD did not move. Ordinary Land fetches origin/main and runs `git push origin <HEAD>:refs/heads/main` " +
		"with no force, adding --no-verify after the gate and any merge-delta tests pass, since those checks cover the pushed tree; " +
		"When origin/main is not an ancestor of HEAD, or the push is refused because main moved, the push step merges origin/main " +
		"into the branch (a merge commit under the default git identity, never a rebase), builds the affected package closure, repeats the fast push checks including qatrust vet and the contract checks, and runs affected tests once over the files " +
		"that differ between the gated tree and the merged tree, then pushes the merge; the review is not run again. It merges at most 3 times; a conflict fails " +
		"and names the merge to run by hand. The push step carries the destructive and prod risks, " +
		"so a real landing needs --allow-risk destructive,prod. The land job's output is the landing record: branch, the commit and tree pushed, " +
		"the tree the gate and review judged, base, merges, the run that gated it, and the review record's path and result."
}

func (Land) Examples() []sparkwing.Example {
	return []sparkwing.Example{
		{Comment: "Preview with freshly fetched main's pipeline", Command: "sparkwing run land --pipeline-ref <fetched-main-SHA> --dry-run"},
		{Comment: "Gate and review without pushing", Command: "sparkwing run land --pipeline-ref <fetched-main-SHA> --stop-at verify --allow-risk destructive,prod"},
		{Comment: "Land the branch with main's pipeline", Command: "sparkwing run land --pipeline-ref <fetched-main-SHA> --allow-risk destructive,prod"},
	}
}

const (
	landBaseRemote = "origin"
	landBaseBranch = "main"
	landBaseRef    = landBaseRemote + "/" + landBaseBranch
)

func (p *Land) Plan(_ context.Context, plan *sparkwing.Plan, in LandArgs, rc sparkwing.RunContext) error {
	if err := refuseLandStepBounds(rc); err != nil {
		return err
	}
	// safety: immutable local repository metadata retains the owner path when
	// a later SDK process starts in a snapshot of the pre-merge commit. Planning
	// does no I/O; authorizing callbacks bind to and verify that owner at runtime.
	repoDir := sparkwing.WorkDir()
	var checks *queuedChecks
	if in.Queued {
		if rc.Git != nil && filepath.IsAbs(rc.Git.Repo) {
			repoDir = filepath.Clean(rc.Git.Repo)
		}
		checks = &queuedChecks{Owner: repoDir, RunID: rc.RunID}
		in.ReviewArgs.base, in.ReviewArgs.checkout = in.QueuedMain, repoDir
		in.ReviewArgs.checks = checks
	}
	if repoDir == "" {
		return errors.New("land: no working directory; run this pipeline from a checkout with a .sparkwing directory")
	}
	if in.Queued && strings.TrimSpace(in.Brief) == "" {
		return errors.New("land: --queued requires a non-empty --brief with the goal to review; for example: --brief 'BW" + "-1234: short intent'")
	}
	if in.Queued && in.QueuedMain == "" {
		return errors.New("land queue: submit through bin/queue-land.sh extracted from freshly fetched origin/main so the plan uses main's gate")
	}
	plan.Concurrency(sparkwing.NewConcurrencyGroup("sparkwing-land", sparkwing.ConcurrencyLimit{Capacity: 1}))
	branch, submitted := "", ""
	if rc.Git != nil {
		branch = rc.Git.Branch
		submitted = rc.Git.SHA
	}
	pre := sparkwing.Job(plan, "preconditions", &landPreconditionsJob{RepoDir: repoDir, Queued: in.Queued, Submitted: submitted, QueuedMain: in.QueuedMain, Checks: checks}).Inline().Cores(lightJobCores)
	if checks != nil {
		checks.Head = sparkwing.RefTo[landHead](pre)
		in.ReviewArgs.head = checks.Head
	}

	var needs []sparkwing.Dep
	if in.Queued {
		policy := sparkwing.Job(plan, policyJobID, &policyJob{Checks: checks, Head: checks.Head}).Inline().Timeout(policyJobTimeout).Needs(pre)
		// perf: the fast steps size their compilers from runtime.NumCPU, not the
		// submitter's GOMAXPROCS, so the reservation counts the same CPUs.
		fast := sparkwing.Job(plan, "fast", &PrePush{Checks: checks, Head: checks.Head}).Inline().
			Timeout(queuedFastTimeout).NoProgressTimeout(queuedFastNoProgressTimeout).
			Cores(float64(prePushReservationCores(runtime.NumCPU()))).Needs(pre).Concurrency(machineSuite)
		joined := sparkwing.Job(plan, "affected-tests", &queuedLandChecks{args: in.ReviewArgs, branch: branch, Checks: checks, Head: checks.Head}).Inline().
			Timeout(affectedPushTestsTimeout).NoProgressTimeout(affectedPushTestsTimeout).
			Cores(lightJobCores+float64(goStepParallelism(affectedPushHost()))).Needs(policy, fast).Concurrency(machineSuite)
		needs = []sparkwing.Dep{policy, fast, joined}
	} else {
		gate := gateJobs(plan, &Gate{}, "gate", false, rc)
		gate[0].Needs(pre)
		for _, n := range gate {
			needs = append(needs, n)
		}
		review := reviewJobNode(plan, in.ReviewArgs, branch, in.PrePushReview).Needs(pre)
		needs = append(needs, review)
	}

	sparkwing.Job(plan, "land", &landJob{
		RepoDir: repoDir,
		RunID:   rc.RunID,
		Queued:  in.Queued,
		Head:    sparkwing.RefTo[landHead](pre),
	}).Inline().Cores(lightJobCores).Needs(needs...)
	return nil
}

func init() {
	sparkwing.Register[LandArgs]("Land", func() sparkwing.Pipeline[LandArgs] { return &Land{} })
}

type gitRunner func(ctx context.Context, args ...string) (string, error)

func gitIn(dir string) gitRunner {
	return func(ctx context.Context, args ...string) (string, error) {
		out, err := runGitIn(ctx, dir, args...)
		return strings.TrimSpace(out), err
	}
}

// safety: the commit the preconditions accepted; every later check compares against it.
type landHead struct {
	Branch string                 `json:"branch"`
	Commit string                 `json:"commit"`
	Tree   string                 `json:"tree"`
	Base   string                 `json:"base"`
	Checks *landCheckRequirements `json:"checks,omitempty"`
}

type landPreconditionsJob struct {
	sparkwing.Base
	sparkwing.Produces[landHead]
	RepoDir    string
	Queued     bool
	Submitted  string
	QueuedMain string
	Checks     *queuedChecks
}

func (j *landPreconditionsJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	return sparkwing.Step(w, "check", func(ctx context.Context) (landHead, error) {
		git := gitIn(j.RepoDir)
		if j.Queued && !sparkwing.IsDryRun(ctx) {
			if err := prepareQueuedLanding(ctx, git, j.RepoDir, j.Submitted, j.QueuedMain); err != nil {
				return landHead{}, err
			}
		}
		head, err := checkLandPreconditions(ctx, git, j.RepoDir)
		if err != nil {
			return landHead{}, err
		}
		if j.Queued && head.Base != j.QueuedMain {
			return landHead{}, queuedMainMoved(j.QueuedMain, head.Base)
		}
		if j.Checks != nil {
			head.Checks = &landCheckRequirements{RunID: j.Checks.RunID, Required: j.Checks.names()}
			sparkwing.Info(ctx, "landing check set: run=%s tree=%s required=%v", head.Checks.RunID, head.Tree, head.Checks.Required)
		}
		sparkwing.Info(ctx, "landing %s at %s (tree %s) onto %s %s", head.Branch, short(head.Commit), short(head.Tree), landBaseRef, short(head.Base))
		return head, nil
	}).SafeWithoutDryRun(), nil
}

func checkLandPreconditions(ctx context.Context, git gitRunner, dir string) (landHead, error) {
	branch, err := git(ctx, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || branch == "" {
		return landHead{}, fmt.Errorf("land: HEAD is detached; switch to the branch you want to land: git -C %s switch <branch>", dir)
	}
	if branch == landBaseBranch {
		return landHead{}, fmt.Errorf("land: the checkout is on %s; land from a work branch: git -C %s switch -c <branch>", landBaseBranch, dir)
	}
	if err := requireClean(ctx, git, dir); err != nil {
		return landHead{}, err
	}
	if issues, err := changelogRepeatedHeadings(dir); err != nil {
		return landHead{}, err
	} else if issues != "" {
		return landHead{}, fmt.Errorf("land: CHANGELOG.md repeats a heading, which the gate's changelog lint refuses:\n%s", issues)
	}
	if err := fetchLandBase(ctx, git, dir); err != nil {
		return landHead{}, err
	}
	head, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return landHead{}, fmt.Errorf("land: resolve HEAD: %w", err)
	}
	tree, err := git(ctx, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return landHead{}, fmt.Errorf("land: resolve HEAD's tree: %w", err)
	}
	base, err := git(ctx, "rev-parse", landBaseRef)
	if err != nil {
		return landHead{}, fmt.Errorf("land: resolve %s: %w", landBaseRef, err)
	}
	if base == head {
		return landHead{}, fmt.Errorf("land: %s is already at HEAD %s, so there is nothing to land", landBaseRef, short(head))
	}
	if err := requireCleanMerge(ctx, git, dir); err != nil {
		return landHead{}, err
	}
	return landHead{Branch: branch, Commit: head, Tree: tree, Base: base}, nil
}

func requireClean(ctx context.Context, git gitRunner, dir string) error {
	status, err := git(ctx, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return fmt.Errorf("land: git status: %w", err)
	}
	if status != "" {
		return fmt.Errorf("land: the checkout has uncommitted changes, so the gated tree would not be the pushed one:\n%s\ncommit them (git -C %s add <paths> && git -C %s commit) or remove them, then rerun sparkwing run land", status, dir, dir)
	}
	return nil
}

func fetchLandBase(ctx context.Context, git gitRunner, dir string) error {
	if _, err := git(ctx, "fetch", "--quiet", landBaseRemote, landBaseBranch); err != nil {
		return fmt.Errorf("land: fetch %s %s to compare against current main: %w\nretry: git -C %s fetch %s %s", landBaseRemote, landBaseBranch, err, dir, landBaseRemote, landBaseBranch)
	}
	return nil
}

func mergeRemedy(dir string) string {
	return fmt.Sprintf("git -C %s fetch %s %s && git -C %s merge %s, then rerun sparkwing run land", dir, landBaseRemote, landBaseBranch, dir, landBaseRef)
}

// perf: a branch behind main that merges cleanly lands; the push step merges
// it after the gate. A conflict fails here, before the gate and review spend
// their time on a branch that cannot land unaided.
func requireCleanMerge(ctx context.Context, git gitRunner, dir string) error {
	if _, err := git(ctx, "merge-base", "--is-ancestor", landBaseRef, "HEAD"); err == nil {
		return nil
	}
	if _, err := git(ctx, "merge-tree", "--write-tree", "--no-messages", "HEAD", landBaseRef); err != nil {
		return fmt.Errorf("land: HEAD does not contain %s and merging it conflicts; merge it: %s", landBaseRef, mergeRemedy(dir))
	}
	sparkwing.Info(ctx, "%s moved past HEAD and merges cleanly; the push step merges it after the gate", landBaseRef)
	return nil
}

type landingRecord struct {
	Branch       string `json:"branch"`
	Commit       string `json:"commit"`
	Tree         string `json:"tree"`
	GatedTree    string `json:"gated_tree"`
	Base         string `json:"base"`
	Merges       int    `json:"merges"`
	GateRun      string `json:"gate_run"`
	ReviewRecord string `json:"review_record"`
	ReviewResult string `json:"review_result"`
	Pushed       bool   `json:"pushed"`
}

type landJob struct {
	sparkwing.Base
	sparkwing.Produces[landingRecord]
	RepoDir string
	RunID   string
	Queued  bool
	Head    sparkwing.Ref[landHead]
	// safety: the push step sets it to what it pushed, so the record names the
	// pushed commit and tree rather than the gated ones.
	landed *landTarget
}

func (j *landJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	verify := sparkwing.Step(w, "verify", func(ctx context.Context) error {
		if j.Queued && !sparkwing.IsDryRun(ctx) && j.Head.Get(ctx).Checks == nil {
			return errors.New("land: queued landing has no authorizing check receipts")
		}
		review, ok, err := j.review(ctx)
		if err != nil {
			return err
		}
		if !ok {
			sparkwing.Info(ctx, "dry run: the review job has no dry-run body, so no review record is checked")
			review = reviewRecord{Tree: j.Head.Get(ctx).Tree, Result: resultPass}
		}
		return verifyLanding(ctx, gitIn(j.RepoDir), j.RepoDir, j.Head.Get(ctx), review)
	}).SafeWithoutDryRun()
	push := sparkwing.Step(w, "push", func(ctx context.Context) error {
		var landed landTarget
		var err error
		if j.Queued {
			landed, err = pushQueuedLanding(ctx, gitIn(j.RepoDir), j.RepoDir, j.Head.Get(ctx))
		} else {
			landed, err = landOnto(ctx, j.RepoDir, j.Head.Get(ctx), recheckMergeDelta)
		}
		if err != nil {
			return err
		}
		j.landed = &landed
		return nil
	}).DryRun(func(ctx context.Context) error {
		if j.Queued {
			head := j.Head.Get(ctx)
			sparkwing.Info(ctx, "dry run: would prove a fast-forward from planned main %s and atomically push gated commit %s with an exact base lease; already-at-target results refuse", short(head.Base), short(head.Commit))
			return nil
		}
		sparkwing.Info(ctx, "dry run: would fetch %s, merge it into %s when it moved (at most %d times, re-checking the files each merge changed), then run git %s",
			landBaseRef, j.Head.Get(ctx).Branch, landMaxMerges, strings.Join(landPushArgs("<HEAD or the merge>", false), " "))
		return nil
	}).Risk("destructive", "prod").Needs(verify)
	return sparkwing.Step(w, "record", func(ctx context.Context) (landingRecord, error) {
		rec, err := j.record(ctx)
		if err != nil {
			return landingRecord{}, err
		}
		sparkwing.Summary(ctx, landingSummary(rec))
		return rec, nil
	}).SafeWithoutDryRun().Needs(push), nil
}

// safety: the review persists in the shared git directory before its job succeeds; land reads that
// canonical record instead of depending on a second copy's blob retention.
func (j *landJob) review(ctx context.Context) (reviewRecord, bool, error) {
	if sparkwing.IsDryRun(ctx) {
		return reviewRecord{}, false, nil
	}
	head := j.Head.Get(ctx)
	common, err := gitIn(j.RepoDir)(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return reviewRecord{}, false, fmt.Errorf("land: locate the review record: %w", err)
	}
	file := reviewRecordPath(filepath.Join(common, "sparkwing-review"), head.Branch)
	rec, err := loadReviewRecord(file)
	if err != nil {
		return reviewRecord{}, false, err
	}
	if rec == nil {
		return reviewRecord{}, false, fmt.Errorf("land: review record %s is missing; rerun sparkwing run land", file)
	}
	if rec.Branch != head.Branch {
		return reviewRecord{}, false, fmt.Errorf("land: review record belongs to branch %q instead of %q; rerun sparkwing run land", rec.Branch, head.Branch)
	}
	return *rec, true, nil
}

func (j *landJob) record(ctx context.Context) (landingRecord, error) {
	head := j.Head.Get(ctx)
	review, ok, err := j.review(ctx)
	if err != nil {
		return landingRecord{}, err
	}
	if !ok {
		review = reviewRecord{Branch: head.Branch, Result: "not run (dry run)"}
	}
	common, err := gitIn(j.RepoDir)(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return landingRecord{}, fmt.Errorf("land: locate the git common dir: %w", err)
	}
	pushed := landTarget{Commit: head.Commit, Tree: head.Tree, Base: head.Base}
	if j.landed != nil {
		pushed = *j.landed
	}
	return landingRecord{
		Branch:       head.Branch,
		Commit:       pushed.Commit,
		Tree:         pushed.Tree,
		GatedTree:    head.Tree,
		Base:         pushed.Base,
		Merges:       pushed.Merges,
		GateRun:      j.RunID,
		ReviewRecord: reviewRecordPath(filepath.Join(common, "sparkwing-review"), review.Branch),
		ReviewResult: review.Result,
		Pushed:       !sparkwing.IsDryRun(ctx),
	}, nil
}

func landingSummary(rec landingRecord) string {
	verb := "Landed"
	if !rec.Pushed {
		verb = "Dry run: would land"
	}
	return fmt.Sprintf("%s `%s` at `%s` on %s\n\n| | |\n| --- | --- |\n| tree | `%s` |\n| gated tree | `%s` |\n| merges of %s | %d |\n| base | `%s` |\n| gate run | `%s` |\n| review | %s, `%s` |\n",
		verb, rec.Branch, short(rec.Commit), landBaseRef, rec.Tree, rec.GatedTree, landBaseRef, rec.Merges, short(rec.Base), rec.GateRun, rec.ReviewResult, rec.ReviewRecord)
}

// safety: the gate and review judged the commit the preconditions accepted, so
// anything that moved HEAD or dirtied the checkout since means the evidence no
// longer describes what would be pushed. Main moving is the push step's to handle.
func verifyLanding(ctx context.Context, git gitRunner, dir string, head landHead, review reviewRecord) error {
	if review.Result != resultPass {
		return fmt.Errorf("land: the review record's result is %q with %d blocking finding(s) open; fix them and rerun sparkwing run land", review.Result, review.BlockingOpen)
	}
	if review.Tree != head.Tree {
		return fmt.Errorf("land: the review judged tree %s but HEAD's tree is %s; rerun sparkwing run land", short(review.Tree), short(head.Tree))
	}
	if err := verifyLandingCheckout(ctx, git, dir, head); err != nil {
		return err
	}
	if !sparkwing.IsDryRun(ctx) {
		if err := verifyLandChecks(ctx, git, head); err != nil {
			return err
		}
	}
	sparkwing.Info(ctx, "review %s on tree %s, HEAD still %s", review.Result, short(head.Tree), short(head.Commit))
	return nil
}

func verifyLandingCheckout(ctx context.Context, git gitRunner, dir string, head landHead) error {
	branch, err := git(ctx, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || branch != head.Branch {
		return fmt.Errorf("land: checkout branch changed from %s to %s during checks; rerun sparkwing run land", head.Branch, branch)
	}
	now, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("land: resolve HEAD: %w", err)
	}
	if now != head.Commit {
		return fmt.Errorf("land: HEAD moved from %s to %s during the run, so the gate and review judged another commit; rerun sparkwing run land", short(head.Commit), short(now))
	}
	if err := requireClean(ctx, git, dir); err != nil {
		return err
	}
	return nil
}

// safety: bounded, so a main that keeps moving fails the land instead of
// merging and re-checking without end.
const landMaxMerges = 3

// safety: Tree is the tree pushed. Only a merge changes it from the gated
// tree, and the merge's own delta is re-checked before the push.
type landTarget struct {
	Commit string
	Tree   string
	Base   string
	Merges int
}

type mergeRecheck func(ctx context.Context, files []string) error

// safety: a refusal because main moved sends land back to merge; any other
// push failure ends the land.
type errMainMoved struct{ error }

// perf: main's own commits passed their land, and the gate and review judged
// this branch, so a clean merge re-checks only the files the merge changed
// The review covers the branch's diff and is not run again.
func landOnto(ctx context.Context, dir string, head landHead, recheck mergeRecheck) (landTarget, error) {
	git := gitIn(dir)
	target := landTarget{Commit: head.Commit, Tree: head.Tree, Base: head.Base}
	var refused error
	for {
		if err := fetchLandBase(ctx, git, dir); err != nil {
			return target, err
		}
		base, err := git(ctx, "rev-parse", landBaseRef)
		if err != nil {
			return target, fmt.Errorf("land: resolve %s: %w", landBaseRef, err)
		}
		if refused != nil && base == target.Base {
			return target, refused
		}
		if _, err := git(ctx, "merge-base", "--is-ancestor", base, target.Commit); err != nil {
			if target.Merges == landMaxMerges {
				return target, fmt.Errorf("land: %s moved again after %d merges; rerun sparkwing run land when main is quieter", landBaseRef, landMaxMerges)
			}
			target, err = mergeLandBase(ctx, git, dir, head.Branch, target, base)
			if err != nil {
				return target, err
			}
			files, err := changedBetween(ctx, dir, head.Tree, target.Tree)
			if err != nil {
				return target, err
			}
			sparkwing.Info(ctx, "merged %s %s into %s as %s; re-checking the %d file(s) the merge changed", landBaseRef, short(base), head.Branch, short(target.Commit), len(files))
			if err := recheck(ctx, files); err != nil {
				return target, fmt.Errorf("land: %s merged cleanly as %s, which the branch now holds, but re-checking the files it changed failed; fix it on the branch and rerun sparkwing run land: %w", landBaseRef, short(target.Commit), err)
			}
		}
		target.Base = base
		refused = pushLanding(ctx, git, dir, target.Commit, target.Tree)
		if refused == nil {
			return target, nil
		}
		if !errors.As(refused, new(errMainMoved)) {
			return target, refused
		}
	}
}

// safety: the merge goes through git merge in the checkout, so it carries the
// developer's identity and signing, and the branch holds what main receives.
// A merge that stops is aborted, leaving the checkout as the gate judged it.
func mergeLandBase(ctx context.Context, git gitRunner, dir, branch string, onto landTarget, base string) (landTarget, error) {
	now, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return onto, fmt.Errorf("land: resolve HEAD: %w", err)
	}
	if now != onto.Commit {
		return onto, fmt.Errorf("land: HEAD moved from %s to %s during the run; rerun sparkwing run land", short(onto.Commit), short(now))
	}
	if err := requireClean(ctx, git, dir); err != nil {
		return onto, err
	}
	msg := fmt.Sprintf("Merge remote-tracking branch '%s' into %s", landBaseRef, branch)
	if _, err := git(ctx, "merge", "--no-ff", "--no-edit", "-m", msg, base); err != nil {
		if _, merging := git(ctx, "rev-parse", "-q", "--verify", "MERGE_HEAD"); merging == nil {
			if _, abortErr := git(ctx, "merge", "--abort"); abortErr != nil {
				err = errors.Join(err, abortErr)
			}
		}
		return onto, fmt.Errorf("land: merging %s %s into %s conflicts, so it cannot land unaided; merge it: %s\n%w", landBaseRef, short(base), branch, mergeRemedy(dir), err)
	}
	commit, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return onto, fmt.Errorf("land: resolve the merge commit: %w", err)
	}
	tree, err := git(ctx, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return onto, fmt.Errorf("land: resolve the merge commit's tree: %w", err)
	}
	return landTarget{Commit: commit, Tree: tree, Base: base, Merges: onto.Merges + 1}, nil
}

func changelogRepeatedHeadings(dir string) (string, error) {
	body, err := readChangelog(dir)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("land: read CHANGELOG.md: %w", err)
	}
	var lines []string
	for _, s := range docs.ParseChangelog(string(body)) {
		for _, issue := range lintSectionHeadingsDedupe(s) {
			lines = append(lines, issue.Format())
		}
	}
	return strings.Join(lines, "\n"), nil
}

// safety: -z and no trimming, so a name holding a newline or leading space
// still reaches the affected-test selection intact.
func changedBetween(ctx context.Context, dir, from, to string) ([]string, error) {
	out, err := runGitIn(ctx, dir, "diff", "-z", "--name-only", "--no-renames", from, to)
	if err != nil {
		return nil, fmt.Errorf("land: list the files the merge changed: %w", err)
	}
	var files []string
	for _, f := range strings.Split(out, "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// safety: the merge must retain every fast push check before skipping the
// hook, while affected tests run once over the merge delta.
func recheckMergeDelta(ctx context.Context, files []string) error {
	if err := runAffectedCompileFiles(ctx, "build", files); err != nil {
		return err
	}
	// safety: main's new packages can interact with this branch even though
	// origin/main..HEAD no longer lists them after the merge.
	branchFiles, _, err := pushRangeScope(ctx, "file(s)", func(files []string) []string { return files })
	if err != nil {
		return err
	}
	mergedFiles := append(append([]string(nil), files...), branchFiles...)
	if err := runPublishedSDKBuildFiles(ctx, mergedFiles, goStepParallelism(currentHost())); err != nil {
		return err
	}
	scope := fmt.Sprintf("%d file(s) in the branch and merge delta", len(mergedFiles))
	for _, check := range []func(context.Context) error{checkChangelogRequired, checkAPISpec, checkTrackedAPISnapshot, checkTypeScriptSDKVersion} {
		if err := check(ctx); err != nil {
			return err
		}
	}
	if err := overPackageFiles(ctx, "vet-touched", "compile", existingGoFiles(mergedFiles), scope, vetTouchedCommand); err != nil {
		return err
	}
	if err := overPackageFiles(ctx, "lint-touched", "lint", existingGoFiles(mergedFiles), scope, fastLintTouchedCommand); err != nil {
		return err
	}
	if err := ensureFrontendDeps(ctx); err != nil {
		return err
	}
	return runAffectedTestFiles(ctx, files, fmt.Sprintf("%d file(s) the merge of %s changed", len(files), landBaseRef), currentHost(), false)
}

// safety: no --force and an explicit commit, so the remote accepts the push
// only as a fast-forward to exactly the gated commit.
// perf: the gate runs every check the pre-push hook makes, the qatrust vet
// included, so re-running the hook on the tree the gate just passed only queued
// behind admission (8.4 minutes of a 632 s push in land #587).
func landPushArgs(commit string, gated bool) []string {
	if gated {
		return []string{"push", "--no-verify", landBaseRemote, commit + ":refs/heads/" + landBaseBranch}
	}
	return []string{"push", landBaseRemote, commit + ":refs/heads/" + landBaseBranch}
}

// safety: the checked tree includes any successful merge-delta recheck; a
// different pushed tree must still pass the hook.
func pushLanding(ctx context.Context, git gitRunner, dir, commit, gatedTree string) error {
	tree, err := git(ctx, "rev-parse", commit+"^{tree}")
	gated := err == nil && tree == gatedTree
	if !gated {
		sparkwing.Info(ctx, "the pushed tree is not the gated tree %s, so the pre-push hook judges it", short(gatedTree))
	}
	out, err := git(ctx, landPushArgs(commit, gated)...)
	if err != nil {
		refused := fmt.Errorf("land: push %s to %s was refused; the push can be retried: %w", short(commit), landBaseRef, err)
		if fetchErr := fetchLandBase(ctx, git, dir); fetchErr != nil {
			return fmt.Errorf("%w\ncould not check whether main moved: %w", refused, fetchErr)
		}
		base, baseErr := git(ctx, "rev-parse", landBaseRef)
		ancestor, ancestryErr := git(ctx, "merge-base", landBaseRef, commit)
		if baseErr != nil || ancestryErr != nil {
			return fmt.Errorf("%w\ncould not check main's ancestry: %w", refused, errors.Join(baseErr, ancestryErr))
		}
		if ancestor != base {
			return errMainMoved{fmt.Errorf("land: %s moved since the gate ran, so the push was refused; merge it: %s\n%w", landBaseRef, mergeRemedy(dir), err)}
		}
		return refused
	}
	if out != "" {
		sparkwing.Info(ctx, "%s", out)
	}
	sparkwing.Info(ctx, "%s fast-forwarded to %s", landBaseRef, short(commit))
	return nil
}
