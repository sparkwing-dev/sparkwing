import assert from "node:assert/strict";
import { before, describe, it } from "node:test";

let api!: typeof import("./api");
let teams!: typeof import("./teams");
let useTeam!: typeof import("./useTeam");
before(async () => {
  api = await import("./api");
  teams = await import("./teams");
  useTeam = await import("./useTeam");
});

describe("console server failures", () => {
  it("hides raw bodies in list, approval and schedule errors", async () => {
    const previousFetch = globalThis.fetch;
    try {
      for (const body of ['{"error":{"message":"private database failure"}}', "<html>proxy failure</html>"]) {
        globalThis.fetch = async () => new Response(body, {
          status: 500, headers: { "X-Request-Id": "req-console-500" },
        });
        for (const call of [
          () => api.listRuns(new URLSearchParams()),
          () => api.getRuns(),
          () => api.getRunAttempts("run"),
          () => api.getNodeLogs("run", "job"),
          () => api.searchRunLogs("run", "needle"),
          () => api.getRunners(),
          () => api.getPipelines(),
          () => api.getTrends(),
          () => api.getRun("run"),
          () => api.getNodeLogCompleteness("run", "job"),
          () => api.getApproval("run", "job"),
          () => api.getCron("schedule"),
          () => api.getCrons(),
          () => api.getPaused("run"),
          () => api.getNodeMetrics("run", "job"),
          () => api.searchRunsGrep("needle"),
          () => api.getPendingApprovals(),
          () => api.getQueue(),
          () => api.getSizing(),
          () => api.getSizingExplanation("build"),
          () => teams.getCapabilities(),
          () => teams.getMe(),
          () => teams.listMembers(),
          () => teams.renameTeam("Team"),
          () => api.cancelRun("run"),
          () => api.deleteRun("run"),
          () => api.releaseNode("run", "job"),
          () => api.resolveApproval("run", "job", "approved", ""),
          () => api.pauseCron("schedule"),
        ]) {
          await assert.rejects(call(), (error: Error) => {
            assert.match(error.message, /Try again/);
            assert.match(error.message, /support@sparkwing.dev/);
            assert.match(error.message, /Request ID: req-console-500/);
            assert.doesNotMatch(error.message, /private|database|html|\{|\}/);
            return true;
          });
        }
      }
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("reports a refused or unreachable read instead of an empty answer", async () => {
    const previousFetch = globalThis.fetch;
    const reads = {
      "Listing runs": () => api.getRuns(),
      "Listing attempts": () => api.getRunAttempts("run"),
      "Reading logs": () => api.getNodeLogs("run", "job"),
      "Searching logs": () => api.searchRunLogs("run", "needle"),
      "Listing runners": () => api.getRunners(),
      "Listing pipelines": () => api.getPipelines(),
      "Reading trends": () => api.getTrends(),
      "Reading the run": () => api.getRun("run"),
      "Checking log completeness": () => api.getNodeLogCompleteness("run", "job"),
      "Reading the approval": () => api.getApproval("run", "job"),
      "Reading the schedule": () => api.getCron("schedule"),
      "Listing schedules": () => api.getCrons(),
      "Reading debug pauses": () => api.getPaused("run"),
      "Reading metrics": () => api.getNodeMetrics("run", "job"),
      "Searching runs": () => api.searchRunsGrep("needle"),
      "Reading pending approvals": () => api.getPendingApprovals(),
      "Reading the admission queue": () => api.getQueue(),
      "Reading learned pricing": () => api.getSizing(),
      "Explaining the price": () => api.getSizingExplanation("build"),
      "Reading capabilities": () => teams.getCapabilities(),
    };
    const refusals: [BodyInit, string][] = [
      ["no access", "no access"],
      [
        JSON.stringify({ error: { code: "FORBIDDEN", message: "this credential cannot read runs", hint: "Sign in again." } }),
        "this credential cannot read runs Sign in again.",
      ],
    ];
    try {
      for (const [action, read] of Object.entries(reads)) {
        for (const [body, said] of refusals) {
          globalThis.fetch = async () => new Response(body, { status: 403 });
          await assert.rejects(read(), { message: `${action} failed (403): ${said}` });
        }
        globalThis.fetch = async () => { throw new TypeError("network down"); };
        await assert.rejects(read(), /network down/);
      }
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("shows a refused action's message without its envelope", async () => {
    const previousFetch = globalThis.fetch;
    const body = JSON.stringify({ error: { code: "conflict", message: "already decided" } });
    try {
      globalThis.fetch = async () => new Response(body, { status: 409 });
      await assert.rejects(api.resolveApproval("run", "job", "approved", ""), { message: "Resolving the approval failed (409): already decided" });
      await assert.rejects(api.pauseCron("schedule"), { message: "Schedule pause failed (409): already decided" });
      await assert.rejects(teams.listMembers(), { message: "List members: already decided" });
      await assert.rejects(api.cancelRun("run"), { message: "Cancelling the run failed (409): already decided" });
      await assert.rejects(api.deleteRun("run"), { message: "Deleting the run failed (409): already decided" });
      await assert.rejects(api.releaseNode("run", "job"), { message: "Releasing the job failed (409): already decided" });
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("asks for the pipelines again after a 404 instead of reporting an empty registry", async () => {
    const previousFetch = globalThis.fetch;
    try {
      globalThis.fetch = async () => new Response(null, { status: 404 });
      await assert.rejects(api.getPipelines(), { message: "Listing pipelines failed (404)" });
      globalThis.fetch = async () => Response.json({ pipelines: [{ name: "build", last_status: "success" }] });
      assert.deepEqual(Object.keys(await api.getPipelines()), ["build"]);
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("says what the admission daemon's own 503 says, and fails on any other", async () => {
    const previousFetch = globalThis.fetch;
    try {
      globalThis.fetch = async () =>
        Response.json({ error: { message: "The local admission daemon did not answer.", hint: "Restart it.", details: { reason: "admission_daemon_silent" } } }, { status: 503 });
      assert.deepEqual(await api.getQueue(), { daemon_error: "The local admission daemon did not answer. Restart it." });
      for (const body of ["upstream connect error", '{"error":{"code":"unavailable","message":"request failed"}}']) {
        globalThis.fetch = async () => new Response(body, { status: 503, headers: { "X-Request-Id": "req-queue-503" } });
        await assert.rejects(api.getQueue(), /Request ID: req-queue-503/, body);
      }
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("reads a 422 as no pricing here, and no other failure", async () => {
    const previousFetch = globalThis.fetch;
    try {
      globalThis.fetch = async () => new Response(null, { status: 422 });
      assert.equal(await api.getSizing(), null);
      await assert.rejects(api.getTrends(), { message: "Reading trends failed (422)" });
      globalThis.fetch = async () => new Response(null, { status: 404 });
      await assert.rejects(api.getSizing(), { message: "Reading learned pricing failed (404)" });
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("treats only a 404 as a missing run, schedule, verdict, explanation or capability set", async () => {
    const previousFetch = globalThis.fetch;
    try {
      globalThis.fetch = async () => new Response("not found", { status: 404 });
      for (const read of [
        () => api.getRun("run"),
        () => api.getCron("schedule"),
        () => api.getNodeLogCompleteness("run", "job"),
        () => api.getSizingExplanation("build"),
        () => teams.getCapabilities(),
      ]) {
        assert.equal(await read(), null);
      }
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("reads team state again after a failed capabilities read", async () => {
    const previousFetch = globalThis.fetch;
    try {
      globalThis.fetch = async () => new Response("not yet", { status: 403 });
      assert.deepEqual(await useTeam.loadTeamState(), {
        status: "unavailable",
        message: "Reading capabilities failed (403): not yet",
      });
      let reads = 0;
      globalThis.fetch = async () => {
        reads++;
        return Response.json({ mode: "local" });
      };
      assert.deepEqual(await useTeam.loadTeamState(), { status: "single-team" });
      assert.deepEqual(await useTeam.loadTeamState(), { status: "single-team" });
      assert.equal(reads, 1, "a successful read is shared");
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("keeps the newer team state when an overtaken read answers last", async () => {
    const previousFetch = globalThis.fetch;
    const answers: ((res: Response) => void)[] = [];
    globalThis.fetch = () => new Promise<Response>((resolve) => answers.push(resolve));
    const seen: string[] = [];
    let unsubscribe = () => {};
    try {
      const overtaken = useTeam.refreshTeamState();
      unsubscribe = useTeam.subscribeTeamState(() => seen.push(useTeam.currentTeamState().status));
      const latest = useTeam.refreshTeamState();
      answers[1](Response.json({ mode: "local" }));
      await latest;
      answers[0](new Response("late", { status: 403 }));
      await overtaken;
      assert.deepEqual(seen, ["single-team"]);
      assert.deepEqual(useTeam.currentTeamState(), { status: "single-team" });
    } finally {
      unsubscribe();
      globalThis.fetch = previousFetch;
    }
  });

  it("uses the deployment support contact and omits an absent request id", async () => {
    const previousFetch = globalThis.fetch;
    const runtime = globalThis as unknown as { window?: { __SPARKWING_SUPPORT_CONTACT__?: string } };
    const previousWindow = runtime.window;
    try {
      runtime.window = { __SPARKWING_SUPPORT_CONTACT__: "help@example.com" };
      globalThis.fetch = async () => new Response("unavailable", { status: 502 });
      await assert.rejects(api.listRuns(new URLSearchParams()), (error: Error) => {
        assert.match(error.message, /contact help@example.com/);
        assert.doesNotMatch(error.message, /Request ID|support@sparkwing.dev|unavailable/);
        assert.equal(api.getConnectionStatus(), "ok");
        return true;
      });
    } finally {
      globalThis.fetch = previousFetch;
      if (previousWindow === undefined) delete runtime.window;
      else runtime.window = previousWindow;
    }
  });
});
