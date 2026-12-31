import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { it } from "node:test";
import { renderToStaticMarkup } from "react-dom/server";
import { runDetailView, type Run, type RunDetailWire } from "@/lib/api";
import SetupPanel from "./SetupPanel";

it("shows queued time instead of a zero start in setup, including cancelled runs", () => {
  for (const status of ["pending", "cancelled"]) {
    const run: Run = {
      id: "before-start", pipeline: "build", status,
      started_at: "0001-01-01T00:00:00Z", created_at: "2026-10-30T10:00:00Z",
      finished_at: status === "cancelled" ? "2026-10-30T10:01:00Z" : undefined,
    };
    const html = renderToStaticMarkup(<SetupPanel run={run} collapsed={false} onToggle={() => {}} />);
    assert.match(html, /Not started/);
    assert.match(html, /queued /);
    assert.doesNotMatch(html, /duration|Jan 1, 1/);
  }
});

function setupText(inputs: Partial<RunDetailWire["inputs"]>): string {
  const wire: RunDetailWire = JSON.parse(readFileSync(join(__dirname, "../lib/testdata/run-detail-jobs.json"), "utf8"));
  Object.assign(wire.inputs, inputs);
  const html = renderToStaticMarkup(<SetupPanel run={runDetailView(wire).run} collapsed={false} onToggle={() => {}} />);
  return html.replace(/<[^>]*>/g, "|").replace(/\|+/g, "|").replaceAll("&#x27;", "'");
}

it("shows the rerun command run detail sends", () => {
  assert.ok(setupText({}).includes("|rerun|sparkwing run hello -- --target=prod|copy|"), setupText({}));
});

it("quotes rerun arguments a shell would split or expand", () => {
  const text = setupText({ reproducer: ["sparkwing", "run", "hello", "--", "--note=it's $HOME now", "--empty="] });
  assert.ok(text.includes("|rerun|sparkwing run hello -- '--note=it'\\''s $HOME now' --empty=|copy|"), text);
});

it("shows the names of the environment variables run detail sends", () => {
  const text = setupText({ env_names: ["DEPLOY_REGION", "LOG_LEVEL"] });
  assert.ok(text.includes("|env|DEPLOY_REGION|LOG_LEVEL|values omitted|"), text);
});

it("shows no rerun or environment row when run detail sends neither", () => {
  assert.doesNotMatch(setupText({ reproducer: null, env_names: null }), /\|(rerun|env)\|/);
});
