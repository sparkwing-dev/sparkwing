import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { before, describe, it } from "node:test";

type RuntimeWindow = {
  location?: {
    pathname: string;
    search: string;
    assign: (url: string) => void;
  };
};
let api!: typeof import("./api");

before(async () => {
  const runtime = globalThis as unknown as { window?: RuntimeWindow };
  const hadWindow = Object.prototype.hasOwnProperty.call(runtime, "window");
  const previousWindow = runtime.window;
  runtime.window = {};
  try {
    api = await import("./api");
  } finally {
    if (hadWindow) runtime.window = previousWindow;
    else delete runtime.window;
  }
});

// The fixtures are what the controller encodes for GET /api/v1/runs/{run} and
// /steps; internal/controller's TestConsoleFixturesMatchTheWireTypes keeps them exact.
function fixture<T = import("./api").RunDetailWire>(name: string): T {
  return JSON.parse(readFileSync(join(__dirname, "testdata", name), "utf8"));
}

function notices(wire: import("./api").RunDetailWire): string[] {
  return api.runDetailView(wire, []).notices.map((notice) => notice.kind);
}

describe("runDetailView", () => {
  it("shows the sealed trust class independently of the branch name", () => {
    const wire = fixture("run-detail-jobs.json");
    for (const trust of ["asserted", "verified-default", "verified", "actions", "schedule"]) {
      wire.inputs.trust_class = trust;
      wire.inputs.git.ref = "refs/heads/main";
      assert.equal(api.runDetailView(wire).run.trust_class, trust);
    }
    delete wire.inputs.trust_class;
    assert.equal(api.runDetailView(wire).run.trust_class, undefined);
  });
  it("shows the requester and the agent that started the run, and no agent when absent", () => {
    const wire = fixture("run-detail-jobs.json");
    const { run } = api.runDetailView(wire);
    assert.equal(run.trigger_user, "octocat");
    assert.equal(run.agent, "claude-code:land-agent");
    const listed = fixture<{ runs: import("./api").Run[] }>("runs-list.json").runs[0];
    assert.equal(listed.agent, "claude-code:land-agent");
    const plain = api.runDetailView(fixture("run-detail-plan-failure.json")).run;
    assert.equal("agent" in plain, false);
  });
  it("marks a run that started with uncommitted changes, which the controller refuses to retry", () => {
    const wire = fixture("run-detail-jobs.json");
    assert.equal("uncommitted_changes" in api.runDetailView(wire).run, false);
    wire.inputs.uncommitted_changes = true;
    assert.equal(api.runDetailView(wire).run.uncommitted_changes, true);
  });
  it("shows a retry's recorded reason and none on a run without one", () => {
    const wire = fixture("run-detail-jobs.json");
    wire.inputs.lineage.retry_of = "run-source";
    wire.inputs.lineage.retry_reason = "flake: DNS timeout in TestX";
    assert.equal(api.runDetailView(wire).run.retry_reason, "flake: DNS timeout in TestX");
    const plain = api.runDetailView(fixture("run-detail-plan-failure.json")).run;
    assert.equal("retry_reason" in plain, false);
  });
  it("does not invent durations for jobs and runs that never started", () => {
    const wire = fixture("run-detail-jobs.json");
    wire.started_at = "0001-01-01T00:00:00Z";
    wire.finished_at = "2026-10-31T12:00:00Z";
    for (const job of wire.jobs) {
      job.started_at = wire.started_at;
      job.finished_at = wire.finished_at;
    }
    const { run, nodes } = api.runDetailView(wire);
    assert.equal(api.runDurationMs(run), 0);
    for (const node of nodes) assert.equal(node.duration_ms, 0);
  });

  it("preserves the dry-run outcome and completion time", () => {
    const wire = fixture("run-detail-plan-failure.json");
    wire.status = "dry_run";
    delete wire.failure;
    const { run, nodes } = api.runDetailView(wire);
    assert.equal(run.status, "dry_run");
    assert.equal(run.finished_at, wire.finished_at);
    assert.equal(run.error, undefined);
    assert.deepEqual(nodes, []);
    assert.equal(api.planFailureHint(run, nodes), null);
  });

  it("preserves dry-run outcomes in run lists", async () => {
    const body = fixture<{ runs: import("./api").Run[] }>("runs-list.json");
    body.runs[0].status = "dry_run";
    const previousFetch = globalThis.fetch;
    globalThis.fetch = async () => Response.json(body);
    try {
      for (const runs of [await api.getRuns(), await api.listRuns(new URLSearchParams())]) {
        assert.equal(runs[0].status, "dry_run");
        assert.equal(runs[0].finished_at, body.runs[0].finished_at);
      }
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("shows a Cloud capacity failure without the plan hint", () => {
    const wire = fixture("run-detail-plan-failure.json");
    wire.reason = "cloud_capacity_unavailable";
    wire.failure = "Cloud capacity is temporarily unavailable. Contact support@sparkwing.dev (Support reference: run-plan)";
    const { run, nodes } = api.runDetailView(wire);
    assert.equal(run.failure_reason, "cloud_capacity_unavailable");
    assert.match(run.error ?? "", /temporarily unavailable\. Contact support@sparkwing\.dev/);
    assert.equal(api.planFailureHint(run, nodes), null);
  });

  it("shows a run that failed to plan with its error and the CLI's hint", () => {
    const { run, nodes } = api.runDetailView(
      fixture("run-detail-plan-failure.json"),
    );
    assert.equal(run.id, "run-plan");
    assert.equal(run.pipeline, "hello");
    assert.equal(run.status, "failed");
    assert.equal(run.repo, "gitlab.com/acme/app");
    assert.equal(run.git_branch, "main");
    assert.equal(run.retry_of, undefined);
    assert.deepEqual(run.args, { target: "***" });
    assert.match(run.error ?? "", /undefined: qaDeliberateUndefined/);
    assert.deepEqual(nodes, []);
    assert.match(
      api.planFailureHint(run, nodes) ?? "",
      /sparkwing pipeline plan --pipeline hello/,
    );
  });

  it("maps jobs, their needs, errors, attempts and steps onto the page's nodes", () => {
    const { run, nodes } = api.runDetailView(
      fixture("run-detail-jobs.json"),
      fixture<{ steps: import("./api").StepDetailWire[] }>("run-steps.json").steps,
    );
    assert.equal(api.planFailureHint(run, nodes), null);
    assert.equal(run.retry_mode, "failed");
    assert.deepEqual(run.reused_jobs, []);
    assert.equal("trigger_source" in run, false);
    assert.deepEqual(run.retry_of, "run-earlier");
    const byID = Object.fromEntries(nodes.map((node) => [node.id, node]));
    const { lint, build, notify, deploy, test } = byID;
    assert.equal(notify.on_failure_of, "build");
    assert.deepEqual([deploy.groups, deploy.approval, deploy.status, deploy.deps], [["release"], true, "pending", ["test"]]);
    assert.deepEqual(lint.deps, []);
    assert.deepEqual(build.deps, ["lint"]);
    assert.equal(build.status, "failed");
    assert.match(build.error ?? "", /cannot use \*\*\* as int value/);
    assert.equal(test.status, "success");
    assert.deepEqual(test.groups, ["checks"]);
    assert.equal(test.duration_ms, 15_000);
    assert.equal(test.summary, "## Test report\n42 passed on the second attempt");
    assert.deepEqual(test.annotations, ["warn: coverage.out:1:2 (to line 3): coverage fell 2%"]);
    assert.deepEqual(
      test.execution_attempts?.map((a) => [a.attempt, a.executor_kind, a.executor_name, a.location, a.outcome, a.failure_reason]),
      [[1, "agent", "mybox", "local", "failed", "step_failed"], [2, "agent", "mybox", "local", "success", undefined]],
    );
    assert.equal(test.failure_reason, undefined);
    assert.deepEqual(
      test.work?.steps?.map((step) => [step.id, step.status, step.annotations, step.summary]),
      [
        ["setup", "passed", undefined, undefined],
        ["unit", "passed", ["checkout_test.go:7: 42 tests"], "## Coverage\n91%"],
      ],
    );
    assert.deepEqual(
      test.step_history?.map((h) => [h.attempt, h.steps.map((step) => [step.id, step.status, step.annotations])]),
      [[1, [["unit", "failed", ["error: checkout_test.go:41: TestCheckout timed out"]]]]],
    );
    assert.deepEqual(
      [run.status, notices(fixture("run-detail-jobs.json"))],
      ["running", ["support_ending", "unclaimed_work"]],
    );
  });

  it("keeps a job's work to its current attempt and earlier steps in labelled history", () => {
    const wire = fixture("run-detail-jobs.json");
    const job = { ...wire.jobs[0], id: "retried", attempt: 2, status: "running", outcome: undefined };
    const step = (attempt: number, id: string, status: string, summary = "") => ({
      job_id: "retried", id, label: "", attempt, status, summary,
      annotations: [{ level: "warn", message: `${id} ${attempt}`, file: "a.go", line: 3 }],
    });
    const { nodes } = api.runDetailView({ ...wire, jobs: [job] }, [
      step(1, "unit", "passed", "OLD PASS"),
      step(1, "setup", "passed"),
      step(2, "setup", "running"),
    ]);
    const [retried] = nodes;
    assert.deepEqual(retried.work?.steps?.map((s) => [s.id, s.status, s.summary]), [["setup", "running", undefined]]);
    assert.deepEqual(retried.work?.steps?.[0].annotations, ["warn: a.go:3: setup 2"]);
    assert.deepEqual(
      retried.step_history?.map((h) => [h.attempt, h.steps.map((s) => s.id)]),
      [[1, ["unit", "setup"]]],
    );
  });

  it("marks steps unavailable instead of showing empty work", () => {
    const detail = api.runDetailView(fixture("run-detail-jobs.json"), null);
    assert.equal(detail.stepsUnavailable, true);
    assert.ok(detail.nodes.every((node) => node.work === undefined));
    assert.equal(api.runDetailView(fixture("run-detail-jobs.json"), []).stepsUnavailable, false);
  });

  it("keeps the run's notices and the job's summary", () => {
    const wire = fixture("run-detail-jobs.json");
    const notice = { kind: "support_ending", version: "v1.2.3", reason: "v1.2.3 support ends soon", hint: "upgrade" };
    const detail = api.runDetailView(
      { ...wire, notices: [notice], jobs: [{ ...wire.jobs[0], summary: "## Deployed" }] },
      [],
    );
    assert.deepEqual(detail.notices, [notice]);
    assert.equal(detail.nodes[0].summary, "## Deployed");
  });

  it("reads a failed or malformed steps answer as unavailable", async () => {
    const runtime = globalThis as unknown as { fetch: typeof fetch };
    const previousFetch = runtime.fetch;
    for (const steps of [new Response("down", { status: 503 }), new Response("{", { status: 200 })]) {
      runtime.fetch = async (input) =>
        String(input).endsWith("/steps")
          ? steps
          : new Response(readFileSync(join(__dirname, "testdata", "run-detail-jobs.json")), { status: 200 });
      try {
        const detail = await api.getRun("run-jobs");
        assert.equal(detail?.stepsUnavailable, true);
        assert.ok((detail?.nodes.length ?? 0) > 0);
      } finally {
        runtime.fetch = previousFetch;
      }
    }
  });

  it("reads the run detail route without the removed include parameter", async () => {
    const runtime = globalThis as unknown as { fetch: typeof fetch };
    const previousFetch = runtime.fetch;
    const requested: string[] = [];
    runtime.fetch = async (input) => {
      requested.push(String(input));
      const name = String(input).endsWith("/steps")
        ? "run-steps.json"
        : "run-detail-plan-failure.json";
      return new Response(readFileSync(join(__dirname, "testdata", name)), {
        status: 200,
      });
    };
    try {
      const detail = await api.getRun("run-plan");
      assert.equal(detail?.run.error?.includes("qaDeliberateUndefined"), true);
    } finally {
      runtime.fetch = previousFetch;
    }
    assert.deepEqual(
      requested.map((url) => new URL(url, "https://dashboard.example").pathname + new URL(url, "https://dashboard.example").search),
      ["/api/v1/runs/run-plan", "/api/v1/runs/run-plan/steps"],
    );
  });
});
