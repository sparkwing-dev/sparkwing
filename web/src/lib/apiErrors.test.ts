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
    };
    try {
      for (const [action, read] of Object.entries(reads)) {
        globalThis.fetch = async () => new Response("no access", { status: 403 });
        await assert.rejects(read(), { message: `${action} failed (403): no access` });
        globalThis.fetch = async () => { throw new TypeError("network down"); };
        await assert.rejects(read(), /network down/);
      }
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("treats only a 404 as a missing run, schedule, verdict or capability set", async () => {
    const previousFetch = globalThis.fetch;
    try {
      globalThis.fetch = async () => new Response("not found", { status: 404 });
      for (const read of [
        () => api.getRun("run"),
        () => api.getCron("schedule"),
        () => api.getNodeLogCompleteness("run", "job"),
        () => teams.getCapabilities(),
      ]) {
        assert.equal(await read(), null);
      }
      for (const status of [401, 403, 500]) {
        globalThis.fetch = async () => new Response("refused", { status });
        await assert.rejects(teams.getCapabilities(), /Reading capabilities/);
      }
    } finally {
      globalThis.fetch = previousFetch;
    }
  });

  it("reads team state again after a failed capabilities read", async () => {
    const previousFetch = globalThis.fetch;
    try {
      globalThis.fetch = async () => new Response("starting", { status: 503 });
      assert.deepEqual(await useTeam.loadTeamState(), { status: "unavailable" });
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
