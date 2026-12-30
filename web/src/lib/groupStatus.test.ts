import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { groupStatus } from "./groupStatus";

const group = (...states: string[]) => groupStatus(states.map((state) =>
  ["ready", "claimed", "running", "pending", "approval_pending"].includes(state) ? { status: state, outcome: "" } : { status: "done", outcome: state }));

describe("groupStatus", () => {
  for (const [states, want] of [
    [["success", "success"], "success"],
    [["success", "memoized", "skipped", "superseded"], "success"],
    [["cancelled", "cancelled"], "cancelled"],
    [["success", "cancelled"], "cancelled"],
    [["skipped", "skipped"], "skipped"],
    [["memoized", "memoized"], "memoized"],
    [["success", "approval_pending"], "approval_pending"],
    [["running", "approval_pending"], "approval_pending"],
    [["success", "ready"], "ready"],
    [["pending", "running"], "running"],
    [["cancelled", "running"], "running"],
    [["running", "failed", "approval_pending"], "failed"],
    [["success", "a_state_added_later"], "a_state_added_later"],
    [["failed", "a_state_added_later"], "failed"],
  ] as const) {
    it(`shows ${want} for ${states.join(", ")}`, () => assert.equal(group(...states), want));
  }
});
