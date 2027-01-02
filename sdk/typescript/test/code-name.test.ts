import assert from "node:assert/strict";
import { test } from "node:test";
import { codeName } from "../src/index.ts";
import { definePipeline, resetPipelines } from "../src/plan.ts";
import { Host, hello } from "./helpers.ts";

const binding = { run_id: "r1", job_id: "build", routes: { url: "http://127.0.0.1:12345", bearer: "hello-only-bearer" } };

async function read(code: Record<string, string>): Promise<string[]> {
  resetPipelines();
  const seen: string[] = [];
  const answer = (): void => {
    try {
      seen.push(codeName());
    } catch (error) {
      seen.push(`error: ${(error as Error).message}`);
    }
  };
  definePipeline({
    name: "fixture",
    plan(plan) {
      answer();
      plan.job("build", answer).skipIf(() => {
        answer();
        return false;
      });
    },
  });
  const host = new Host();
  assert.equal((await host.send({ ...hello, binding: { ...binding, ...code } })).ok, true);
  const planned = await host.send({ id: "plan", op: "plan", pipeline: "fixture", args: {}, run: { run_id: "r1", pipeline: "fixture" } });
  assert.equal(planned.ok, true);
  assert.equal((await host.send({ id: "step", op: "run_step", job: "build", step: "run", attempt: 1, settled: [] })).ok, true);
  assert.equal((await host.send({ id: "eval", op: "eval", closure: planned.result.jobs[0].closures.skip_if[0] })).ok, true);
  host.input.end();
  await host.done;
  return seen;
}

const outside = "error: codeName is only available inside a job or step body or callback";

test("codeName answers in a step body and not during planning", async () => {
  assert.throws(() => codeName(), /only available inside a job or step body or callback/);
  assert.deepEqual((await read({ code_name: "stored-name" })).slice(0, 2), [outside, "stored-name"]);
  assert.deepEqual((await read({ code_name: "stored-name", code_name_unknown: "stored reason" })).slice(0, 2), [outside, "stored-name"]);
  assert.deepEqual((await read({ code_name_unknown: "stored reason" })).slice(0, 2), [outside, "error: stored reason"]);
  assert.deepEqual((await read({})).slice(0, 2), [outside, "error: this engine does not report a code name"]);
});

test("codeName answers in a skipIf callback", async () => {
  assert.equal((await read({ code_name: "stored-name" }))[2], "stored-name");
});
