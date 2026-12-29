import assert from "node:assert/strict";
import { describe, it } from "node:test";
import type { Node } from "./api";
import { jobWaitText, waitingNode } from "./jobWait";

const node = (id: string, status: string, more: Partial<Node> = {}): Node => ({ id, status, outcome: "", deps: [], duration_ms: 0, ...more });
const now = Date.parse("2026-11-14T07:03:00Z");

describe("jobWaitText", () => {
  it("shows the reason with the whole wait, and a started job's wait", () => {
    assert.equal(jobWaitText({ status_detail: "waiting for approval", waiting_since: "2026-11-14T07:00:00Z" }, now), "waiting for approval (waited 3m 0s so far)");
    assert.equal(jobWaitText({ waited_ms: 180_000 }, now), "waited 3m 0s to start");
    assert.equal(jobWaitText({ status_detail: "waiting for jobs it needs: build" }, now), "waiting for jobs it needs: build");
    assert.equal(jobWaitText({ waited_ms: 20 }, now), "");
  });
});

describe("waitingNode", () => {
  const late = node("late", "pending", { waiting_since: "2026-11-14T07:01:00Z" });
  const early = node("early", "running", { waiting_since: "2026-11-14T07:00:00Z" });
  it("names the longest wait only while nothing executes", () => {
    assert.equal(waitingNode({}, [late, early, node("needs", "pending")])?.id, "early");
    assert.equal(waitingNode({}, [late, early, node("busy", "running")]), undefined);
    assert.equal(waitingNode({ finished_at: "2026-11-14T07:02:00Z" }, [late]), undefined);
    assert.equal(waitingNode({}, [node("needs", "pending")]), undefined);
  });
});
