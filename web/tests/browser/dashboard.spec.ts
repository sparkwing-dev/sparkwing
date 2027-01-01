import AxeBuilder from "@axe-core/playwright";
import { type Page, type Route } from "@playwright/test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "./fixtures";
import { startStaticDashboard } from "./static-server";

// wire reads a response the Go controller encodes, generated into
// web/src/lib/testdata by internal/controller's TestConsoleFixturesMatchTheWireTypes,
// so the mocks below speak the controller's real shapes.
function wire<T = Record<string, unknown>>(name: string): T {
  return JSON.parse(
    readFileSync(join(__dirname, "..", "..", "src", "lib", "testdata", name), "utf8"),
  ) as T;
}
type WireRecord = Record<string, unknown>;
const runDetailFixture = wire("run-detail-jobs.json");
const jobTemplate = (runDetailFixture.jobs as WireRecord[])[0];
const attemptTemplate = (runDetailFixture.attempts as WireRecord[])[0];
const runnerTemplate = wire<{ runners: WireRecord[] }>("runners.json").runners[0];
const pipelinesFixture = wire("pipelines.json");
const runCreatedFixture = wire("run-created.json");
const schedulesFixture = wire<{ health: WireRecord & { timer: WireRecord }; schedules: WireRecord[] }>("schedules.json");
const scheduleTemplate = schedulesFixture.schedules[0];
const fireTemplate = wire<{ fires: WireRecord[] }>("schedule-detail.json").fires[0];



const finishedRun = {
  id: "run-20260827-001",
  pipeline: "deploy-production",
  status: "success",
  trigger_source: "github",
  git_branch: "main",
  git_sha: "abc1234def5678",
  repo: "sparkwing-dev/sparkwing",
  started_at: "2026-08-27T18:00:00Z",
  finished_at: "2026-08-27T18:01:30Z",
};

const runningRun = {
  ...finishedRun,
  id: "run-20260827-002",
  pipeline: "pre-commit",
  status: "running",
  started_at: "2026-08-27T18:05:00Z",
  finished_at: undefined,
};

test("keeps wide activity rows to two lines and narrow rows readable in full", async ({ page }) => {
  const longRun = {
    ...finishedRun,
    id: "run-20260827-long",
    repo: `owner/${"repository".repeat(15)}`,
    pipeline: "pipeline".repeat(18),
    git_branch: "feature/".repeat(20),
    trigger_source: "trigger".repeat(15),
    error: "failure detail ".repeat(80),
    status: "failed",
  };
  await installMockAPI(page, { runs: [longRun, finishedRun] });
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto("/runs");
    const long = page.locator('[data-run-id="run-20260827-long"]').first();
    const short = page.locator('[data-run-id="run-20260827-001"]').first();
    await expect(long).toBeVisible();
    await expect(short).toBeVisible();
    const sizes = await Promise.all([long, short].map((row) => row.evaluate((el) => ({
      height: el.getBoundingClientRect().height,
      overflow: el.scrollHeight - el.clientHeight,
    }))));
    const metadataOverflow = await long.evaluate((row) => {
      const values = Array.from(row.querySelectorAll<HTMLElement>("span.relative.inline-flex"));
      return values.some((value) => {
        const text = value.querySelector<HTMLElement>(".truncate");
        if (!text) return false;
        return text.getBoundingClientRect().right > value.getBoundingClientRect().right + 1;
      });
    });
    expect(metadataOverflow).toBe(false);
    if (width >= 1024) {
      const identityWidth = await short.locator("div.grid").first().evaluate((grid) => ({
        available: grid.getBoundingClientRect().width,
        metadata: grid.firstElementChild!.getBoundingClientRect().width,
      }));
      expect(identityWidth.metadata).toBeGreaterThan(identityWidth.available * 0.75);
      expect(sizes[0].height).toBe(sizes[1].height);
      expect(sizes[0].height).toBe(56);
    } else {
      // Narrow rows wrap so the repository, pipeline and branch read in full.
      await expect(long).toContainText(longRun.repo.split("/").pop()!);
      await expect(long).toContainText(longRun.pipeline);
      await expect(long).toContainText(longRun.git_branch);
      expect(sizes[0].height).toBeGreaterThan(sizes[1].height);
      expect(await long.evaluate((row) => row.scrollWidth - row.clientWidth)).toBeLessThanOrEqual(0);
      // Full text in the DOM is not enough: a truncated label keeps it, so check nothing is clipped.
      const clipped = await long.evaluate((row) =>
        Array.from(row.querySelectorAll<HTMLElement>("span.relative.inline-flex span.block")).filter(
          (label) => label.scrollWidth > label.clientWidth + 1,
        ).map((label) => label.textContent),
      );
      expect(clipped).toEqual([]);
    }
    expect(sizes[0].overflow).toBeLessThanOrEqual(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);
  }
});

test("Home shows the latest default-branch failure and optional feature failures", async ({ page }) => {
  await installMockAPI(page, {
    runs: [
      { ...finishedRun, id: "old-red", repo: "product", status: "failed", error: "old failure", started_at: "2026-08-27T18:00:00Z" },
      { ...finishedRun, id: "new-green", repo: "owner/product", status: "success", started_at: "2026-08-27T18:02:00Z" },
      { ...finishedRun, id: "current-red", repo: "owner/other", status: "failed", error: "current failure reason", started_at: "2026-08-27T18:03:00Z" },
      { ...finishedRun, id: "feature-red", repo: "owner/product", git_branch: "feature/demo", status: "failed", error: "feature failure reason", started_at: "2026-08-27T18:04:00Z" },
    ],
  });
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Needs attention" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Recently Failed Pipelines (default branch)" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Recently Recovered Pipelines (default branch)" })).toBeVisible();
  await expect(page.locator('a[href="/runs?run=new-green"]')).toBeHidden();
  await page.getByText("Recently Recovered Pipelines (default branch)").click();
  await expect(page.locator('a[href="/runs?run=new-green"]')).toBeVisible();
  await expect(page.getByText("current failure reason")).toBeVisible();
  await expect(page.getByText("old failure")).toHaveCount(0);
  await expect(page.getByText("feature failure reason")).toHaveCount(0);
  await page.getByRole("checkbox", { name: "All branches" }).check();
  await expect(page.getByRole("heading", { name: "Recently Failed Pipelines (all branches)" })).toBeVisible();
  await expect(page.getByText("feature failure reason")).toBeVisible();
});

const finishedDetail = {
  run: finishedRun,
  nodes: [
    {
      id: "verify",
      status: "success",
      outcome: "success",
      deps: [],
      started_at: "2026-08-27T18:00:00Z",
      finished_at: "2026-08-27T18:01:30Z",
      duration_ms: 90_000,
      work: {
        steps: [
          {
            id: "tests",
            status: "passed",
            started_at: "2026-08-27T18:00:00Z",
            finished_at: "2026-08-27T18:01:30Z",
            duration_ms: 90_000,
          },
        ],
      },
    },
  ],
};

test("keeps a long node name visible beside its location icon", async ({ page }) => {
  const longName = "verify-production-release-checks";
  const detail = {
    ...finishedDetail,
    nodes: [{
      ...finishedDetail.nodes[0],
      id: longName,
      execution_attempts: [{
        attempt: 1,
        executor_kind: "runner",
        executor_name: "mybox",
        location: "local",
        started_at: "2026-08-27T18:00:00Z",
        finished_at: "2026-08-27T18:01:30Z",
        outcome: "success",
      }],
    }],
  };
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: detail },
  });
  await page.goto(`/runs?run=${finishedRun.id}`);
  const row = page.locator(`[data-node-id="${longName}"]`).first();
  await expect(row).toBeVisible();
  await expect(row.getByText(longName, { exact: true })).toBeVisible();
  const label = row.getByText(longName, { exact: true });
  const fit = await label.evaluate((element) => {
    const style = getComputedStyle(element);
    const labelBox = element.getBoundingClientRect();
    const rowBox = element.closest("[data-node-id]")!.getBoundingClientRect();
    return {
      clipped: element.scrollWidth > element.clientWidth,
      ellipsis: style.textOverflow === "ellipsis",
      inside: labelBox.right <= rowBox.right,
    };
  });
  expect(fit).toEqual({ clipped: true, ellipsis: true, inside: true });
  await expect(label).toHaveAttribute("title", longName);
  await expect(row.getByText("Local", { exact: true })).toHaveCount(0);
  const rowSite = row.getByLabel("Ran on mybox (your machine)");
  await expect(rowSite).toBeVisible();
  await rowSite.focus();
  await expect(rowSite.getByRole("tooltip")).toBeVisible();
  await page.getByRole("button", { name: /DAG/ }).click();
  const dagSite = page.locator('svg [role="img"][aria-label="Ran on mybox (your machine)"]');
  await expect(dagSite).toBeVisible();
  await dagSite.hover();
  await expect(page.locator("svg text", { hasText: "Ran on mybox (your machine)" })).toBeVisible();
  await page.mouse.move(0, 0);
  await dagSite.focus();
  await expect(page.locator("svg text", { hasText: "Ran on mybox (your machine)" })).toBeVisible();
});

test("shows the run's notices, job summaries and earlier attempts' steps", async ({ page }) => {
  const detail = {
    ...finishedDetail,
    notices: [{ kind: "support_ending", version: "v1.2.3", reason: "Engine v1.2.3 support ends soon.", hint: "Upgrade the pipeline's sparkwing module." }],
    nodes: finishedDetail.nodes.map((node) => ({
      ...node,
      summary: "## Deployed to staging",
      attempt: 2,
      step_history: [{ attempt: 1, steps: [{ id: "flaky", status: "failed" }] }],
      execution_attempts: [
        { attempt: 1, executor_kind: "runner", executor_name: "a", location: "local", outcome: "failed" },
        { attempt: 2, executor_kind: "runner", executor_name: "b", location: "local", outcome: "success" },
      ],
    })),
  };
  await installMockAPI(page, { runs: [finishedRun], details: { [finishedRun.id]: detail } });
  await page.goto(`/runs?run=${finishedRun.id}&node=verify`);
  await expect(page.getByText("Engine v1.2.3 support ends soon.")).toBeVisible();
  await expect(page.getByText("Deployed to staging")).toBeVisible();
  await expect(page.getByTestId("attempt-1-steps")).toHaveText("Attempt 1 steps: flaky failed");
  await expect(page.locator('[data-step-id="flaky"]')).toHaveCount(0);
});

test("a paused job shows the command that attaches to it", async ({ page }) => {
  await installMockAPI(page, { runs: [finishedRun], details: { [finishedRun.id]: finishedDetail } });
  await page.route("**/debug-pauses", (route) => route.fulfill({ json: { pauses: [
    { run_id: finishedRun.id, node_id: "verify", reason: "requested", paused_at: finishedRun.started_at, expires_at: finishedRun.finished_at },
  ] } }));
  await page.goto(`/runs?run=${finishedRun.id}`);
  await expect(page.getByTitle("copy attach command")).toHaveText(`$ sparkwing debug attach --run ${finishedRun.id} --job verify`);
});

test("the pipelines view opens for a run id that holds a quote", async ({ page }) => {
  await installMockAPI(page, { runs: [finishedRun] });
  await page.goto(`/runs?view=pipelines&run=${encodeURIComponent('odd"]id')}`);
  await expect(page.getByText(finishedRun.pipeline).first()).toBeVisible();
});

test("a run opens at a job whose id holds a quote", async ({ page }) => {
  const odd = 'odd"]id';
  const detail = { ...finishedDetail, nodes: finishedDetail.nodes.map((node) => ({ ...node, id: odd })) };
  await installMockAPI(page, { runs: [finishedRun], details: { [finishedRun.id]: detail } });
  await page.goto(`/runs?run=${finishedRun.id}&node=${encodeURIComponent(odd)}`);
  await page.getByRole("button", { name: /DAG/ }).click();
  await expect(page.locator("svg text", { hasText: odd })).toBeVisible();
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
});

test("find in run starts at the first match, or the last when going back", async ({ page }) => {
  const job = finishedDetail.nodes[0];
  const detail = { ...finishedDetail, nodes: [job, { ...job, id: "verify-docs" }] };
  await installMockAPI(page, { runs: [finishedRun], details: { [finishedRun.id]: detail } });
  await page.goto(`/runs?run=${finishedRun.id}`);
  const find = page.getByPlaceholder("find in run");
  await find.fill("verify");
  await expect(page.getByText("2 matches", { exact: true })).toBeVisible();
  await find.press("Enter");
  await expect(page.getByText("1/2", { exact: true })).toBeVisible();
  await find.press("Enter");
  await expect(page.getByText("2/2", { exact: true })).toBeVisible();

  await find.fill("verif");
  await expect(page.getByText("2 matches", { exact: true })).toBeVisible();
  await find.press("Shift+Enter");
  await expect(page.getByText("2/2", { exact: true })).toBeVisible();
});

test("a cancelled step has one colour in the job list and the step graph", async ({ page }) => {
  const job = finishedDetail.nodes[0];
  const steps = [{ ...job.work.steps[0], id: "stopped", status: "cancelled" }];
  const detail = { ...finishedDetail, nodes: [{ ...job, work: { steps } }] };
  await installMockAPI(page, { runs: [finishedRun], details: { [finishedRun.id]: detail } });
  await page.goto(`/runs?run=${finishedRun.id}&node=verify`);
  await page.getByTitle("expand steps").click();
  const listed = await page.locator('div[title^="stopped · cancelled"] span.rounded-full')
    .evaluate((dot) => getComputedStyle(dot).backgroundColor);
  await page.getByRole("button", { name: /^DAG/ }).click();
  const graphed = await page.locator('g[data-step-id="stopped"] circle')
    .evaluate((dot) => getComputedStyle(dot).fill);
  const amber = await page.evaluate(() => {
    const probe = document.body.appendChild(document.createElement("div"));
    probe.style.backgroundColor = "var(--color-amber-400)";
    const colour = getComputedStyle(probe).backgroundColor;
    probe.remove();
    return colour;
  });
  expect(listed).toBe(amber);
  expect(graphed).toBe(amber);
});

test("Setup opens another run by its exact id", async ({ page }) => {
  const odd = 'odd"]&id';
  const run = { ...finishedRun, retry_of: odd };
  await installMockAPI(page, { runs: [run], details: { [run.id]: { ...finishedDetail, run } } });
  await page.goto(`/runs?run=${run.id}`);
  await page.getByRole("button", { name: "Setup", exact: true }).click();
  await page.getByRole("button", { name: `#${odd}`, exact: true }).click();
  await expect.poll(() => new URL(page.url()).searchParams.get("run")).toBe(odd);
});

const copyDetail = {
  ...finishedDetail,
  nodes: finishedDetail.nodes.map((node) => ({ ...node, summary: "## Deployed to staging" })),
};
const pausedJob = { run_id: finishedRun.id, node_id: "verify", reason: "requested", paused_at: finishedRun.started_at, expires_at: finishedRun.finished_at };

const copyControls: { name: string; query?: string; press: (page: Page) => Promise<void> }[] = [
  { name: "the run id in the header", press: (page) => page.getByTitle("copy run id").first().click() },
  {
    name: "the run id in Setup",
    press: async (page) => {
      await page.getByRole("button", { name: "Setup", exact: true }).click();
      await page.getByTitle("copy run id").last().click();
    },
  },
  { name: "a job summary", press: (page) => page.getByTitle("copy markdown source").first().click() },
  {
    name: "a job's logs",
    query: `?run=${finishedRun.id}&node=verify`,
    press: async (page) => {
      await page.getByRole("button", { name: "Logs", exact: true }).click();
      await page.getByTitle("Copy all logs").click();
    },
  },
  { name: "the attach command", press: (page) => page.getByTitle("copy attach command").click() },
  {
    name: "a tip",
    press: (page) => page.getByText("Tips", { exact: true }).locator("..").getByRole("button", { name: "copy", exact: true }).first().click(),
  },
  {
    name: "a filter value",
    query: "",
    press: async (page) => {
      await page.locator(`[data-run-id="${finishedRun.id}"]`).locator("span.cursor-pointer").filter({ hasText: finishedRun.pipeline }).click();
      await page.getByRole("button", { name: "⧉ copy" }).click();
    },
  },
  {
    name: "a run's start time",
    query: "",
    press: async (page) => {
      await page.locator(`[data-run-id="${finishedRun.id}"]`).getByText("→", { exact: true }).locator("xpath=preceding-sibling::span[1]").click();
      await page.getByRole("button", { name: "⧉ copy" }).click();
    },
  },
];

for (const { name, query = `?run=${finishedRun.id}`, press } of copyControls) {
  test(`a blocked copy of ${name} says so`, async ({ page }) => {
    await page.addInitScript(() => {
      navigator.clipboard.writeText = () => Promise.reject(new DOMException("denied", "NotAllowedError"));
    });
    await installMockAPI(page, { runs: [finishedRun], details: { [finishedRun.id]: copyDetail } });
    await page.route("**/debug-pauses", (route) => route.fulfill({ json: { pauses: [pausedJob] } }));
    await page.clock.install();
    await page.goto(`/runs${query}`);
    await expect(page.locator(`[data-run-id="${finishedRun.id}"]`).first()).toBeVisible();
    await page.clock.pauseAt(Date.now() + 1_000);
    await press(page);
    await expect(page.getByRole("button", { name: "dismiss" }).locator("xpath=preceding-sibling::span")).toHaveText([
      "Copy failed: the browser refused clipboard access. Select the text and copy it yourself.",
    ]);
    await expect(page.getByRole("button", { name: "copied", exact: true })).toHaveCount(0);
  });
}

test("says when a run's steps could not be read", async ({ page }) => {
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
    stepsStatus: 503,
  });
  await page.goto(`/runs?run=${finishedRun.id}`);
  await expect(page.getByText(/Steps unavailable/)).toBeVisible();
  await expect(page.locator('[data-node-id="verify"]').first()).toBeVisible();
});

function isoFromNow(ms: number): string {
  return new Date(Date.now() + ms).toISOString();
}

const armedCron = {
  ...scheduleTemplate,
  id: "crn_0123456789ab",
  name: "dotfiles/nightly-vault-sweep",
  schedule_name: "default",
  repo_path: "/home/me/code/dotfiles",
  pipeline: "nightly-vault-sweep",
  where: "local",
  cron: "0 3 * * *",
  tz: "America/Denver",
  overlap: "skip",
  catch_up_ns: 3_600_000_000_000,
  args: {},
  lock: { ref: "", binary: "", digest: "", state: "follows" },
  override: { fields: [], stale: false, set_at: "" },
  effective: {
    cron: "0 3 * * *",
    tz: "America/Denver",
    overlap: "skip",
    catch_up_ns: 3_600_000_000_000,
    args: {},
  },
  paused: false,
  declared: true,
  state: "armed",
  state_detail: "",
  armed_at: isoFromNow(-4 * 3_600_000),
  updated_at: isoFromNow(-60_000),
  last_fired_at: isoFromNow(-9 * 3_600_000),
  last_run_id: "run_abc",
  last_outcome: "fired",
  next_due_at: isoFromNow(4 * 3_600_000),
};

const pausedCron = {
  ...armedCron,
  id: "crn_ffeeddccbbaa",
  name: "sparkwing/weekly-bench/host",
  schedule_name: "host",
  repo_path: "/home/me/code/sparkwing",
  pipeline: "weekly-bench",
  cron: "0 4 * * 0",
  effective: { ...armedCron.effective, cron: "0 4 * * 0" },
  paused: true,
  state: "paused",
  last_outcome: "skipped_overlap",
  last_run_id: "",
  last_fired_at: null,
};

const undeclaredCron = {
  ...armedCron,
  id: "crn_aabbccddeeff",
  name: "dotfiles/retired-sweep",
  pipeline: "retired-sweep",
  declared: false,
  state: "undeclared",
  next_due_at: null,
};

// A schedule running a pinned binary the checkout has since moved past.
const aheadCron = {
  ...armedCron,
  id: "crn_beefcafe0011",
  name: "dotfiles/nightly-rebuild",
  pipeline: "nightly-rebuild",
  lock: {
    ref: "abc1234def567890",
    binary: "/home/me/.sparkwing/crons/crn_beefcafe0011/pipeline",
    digest: "sha256:2f6c",
    state: "ahead",
  },
  state_detail: "locked, checkout ahead",
};

// A schedule this host runs on its own expression, set against a declaration
// the repo has changed since.
const overriddenCron = {
  ...armedCron,
  id: "crn_0f0f0f0f0f0f",
  name: "dotfiles/vault-sweep",
  pipeline: "vault-sweep",
  args: { depth: "deep" },
  override: {
    fields: ["cron"],
    stale: true,
    set_at: isoFromNow(-72 * 3_600_000),
  },
  effective: {
    ...armedCron.effective,
    cron: "0 5 * * *",
    args: { depth: "deep" },
  },
};

const healthyCronTimer = {
  ...schedulesFixture.health.timer,
  installed: true,
  foreign: false,
  enabled: true,
  stale: false,
  path: "/home/me/.config/systemd/user/sparkwing-crons.timer",
  binary: "/home/me/.local/bin/sparkwing",
  detail: "timer enabled; last tick 12s ago",
};

const healthyCronHealth = {
  ...schedulesFixture.health,
  timer: healthyCronTimer,
  last_tick: {
    at: isoFromNow(-12_000),
    host: "wsl",
    version: "v0.42.0",
    error: "",
  },
  tick_stale: false,
  schedules: 3,
  armed: 1,
  paused: 1,
  undeclared: 1,
  locked: 0,
  following: 3,
  ahead: 0,
  missing_binary: 0,
  stale_override: 0,
  detail: "1 schedule armed on this host",
  remedy: "",
};

const cronsOverview = {
  ...schedulesFixture,
  upcoming: [],
  health: healthyCronHealth,
  schedules: [armedCron, pausedCron, undeclaredCron],
};

const noCronsOverview = {
  ...schedulesFixture,
  health: {
    ...schedulesFixture.health,
    timer: { ...schedulesFixture.health.timer, detail: "no timer installed" },
    schedules: 0,
    armed: 0,
    following: 0,
    detail: "no schedules armed on this host",
  },
  schedules: [],
  upcoming: [],
};

const cronDetail = {
  schedule: armedCron,
  fires: [
    {
      ...fireTemplate,
      id: "crf_02",
      schedule_id: armedCron.id,
      due_at: isoFromNow(-9 * 3_600_000),
      decided_at: isoFromNow(-9 * 3_600_000 + 800),
      outcome: "fired",
      run_id: "run_abc",
      detail: "",
      args: { depth: "deep" },
      run_status: "success",
    },
    {
      ...fireTemplate,
      id: "crf_01",
      schedule_id: armedCron.id,
      due_at: isoFromNow(-33 * 3_600_000),
      decided_at: isoFromNow(-33 * 3_600_000 + 600),
      outcome: "skipped_overlap",
      run_id: "",
      detail: "previous run still holding admission",
      args: {},
      run_status: "",
    },
  ],
  upcoming: [isoFromNow(4 * 3_600_000), isoFromNow(28 * 3_600_000)],
};

type ViewNode = Record<string, unknown> & {
  id: string;
  status?: string;
  outcome?: string;
  error?: string;
  status_detail?: string;
  started_at?: string;
  finished_at?: string;
  execution_attempts?: Record<string, unknown>[];
};

// wireDetail encodes a test's run and nodes as GET /api/v1/runs/{run} does,
// starting from the controller's own encoding of a run detail, job and attempt.
function wireDetail(detail: Record<string, unknown>): Record<string, unknown> {
  const run = detail.run as Record<string, unknown>;
  const nodes = (detail.nodes ?? []) as ViewNode[];
  const terminal = ["success", "failed", "cancelled", "skipped", "superseded", "memoized"];
  const inputs = runDetailFixture.inputs as WireRecord;
  const out: WireRecord = {
    ...runDetailFixture,
    id: run.id,
    status: run.status,
    failure: run.error,
    inputs: {
      ...inputs,
      pipeline: run.pipeline,
      args: run.args ?? {},
      git: {
        repository: { key: "", display: run.repo ?? "" },
        ref: run.git_branch ?? "",
        sha: run.git_sha ?? "",
      },
      lineage: { parent_run_id: run.parent_run_id ?? "", parent_job_id: "", retry_of: run.retry_of ?? "" },
    },
    jobs: nodes.map((node) => ({
      ...jobTemplate,
      id: node.id,
      needs: (node.deps as string[] | undefined)?.length ? node.deps : undefined,
      groups: node.groups,
      on_failure_of: node.on_failure_of,
      approval: node.approval,
      status: terminal.includes(node.status ?? "") ? "done" : node.status,
      outcome: node.outcome || (terminal.includes(node.status ?? "") ? node.status : undefined),
      status_detail: node.status_detail,
      error: node.error,
      attempt: currentAttempt(node),
      summary: node.summary,
      started_at: node.started_at,
      finished_at: node.finished_at,
    })),
    attempts: nodes.flatMap((node) =>
      (node.execution_attempts ?? []).map((attempt) => ({
        ...attemptTemplate,
        job_id: node.id,
        attempt: attempt.attempt ?? 1,
        outcome: attempt.outcome,
        reason: attempt.failure_reason,
        executor: attempt.executor_kind ?? "",
        executor_name: attempt.executor_name,
        location: attempt.location,
        started_at: attempt.started_at,
        finished_at: attempt.finished_at,
      })),
    ),
    started_at: run.started_at,
    finished_at: run.finished_at,
    retry: undefined,
    notices: detail.notices ?? [],
  };
  return JSON.parse(JSON.stringify(out));
}

function currentAttempt(node: ViewNode): number {
  return (node.attempt as number | undefined) ?? (node.execution_attempts?.length || 1);
}

// wireSteps encodes a test's node steps as GET /api/v1/runs/{run}/steps does:
// the current attempt's work, then any earlier attempts' steps.
function wireSteps(detail: Record<string, unknown> | undefined): Record<string, unknown> {
  const nodes = (detail?.nodes ?? []) as ViewNode[];
  const attempts = (node: ViewNode) => [
    ...((node.step_history as { attempt: number; steps: WireRecord[] }[] | undefined) ?? []),
    { attempt: currentAttempt(node), steps: (node.work as { steps?: WireRecord[] } | undefined)?.steps ?? [] },
  ];
  return {
    steps: nodes.flatMap((node) =>
      attempts(node).flatMap(({ attempt, steps }) => steps.map((step) => ({
        job_id: node.id,
        id: step.id,
        label: "",
        attempt,
        status: step.status ?? "running",
        outcome: step.status === "passed" ? "success" : step.status === "running" ? undefined : step.status,
        annotations: (step.annotations as string[] | undefined)?.map((message) => ({ level: "", message })),
        summary: step.summary,
        started_at: step.started_at,
        finished_at: step.finished_at,
      }))),
    ),
  };
}

type MockAPIOptions = {
  runs?: Record<string, unknown>[];
  details?: Record<string, Record<string, unknown>>;
  runners?: Record<string, unknown>[];
  unauthorized?: boolean;
  failPath?: string;
  onDetail?: (route: Route, runID: string) => Promise<boolean>;
  stepsStatus?: number;
  onNodeMetrics?: (
    route: Route,
    runID: string,
    nodeID: string,
  ) => Promise<boolean>;
  nodeMetrics?: Record<string, Record<string, unknown>>;
  onEventStream?: (route: Route) => Promise<void>;
  onLogStream?: (route: Route) => Promise<void>;
  onRequest?: (route: Route) => void;
  crons?: Record<string, unknown> | (() => Record<string, unknown>);
  queue?: Record<string, unknown>;
  cronDetail?: Record<string, unknown>;
  onCronAction?: (id: string, action: string) => void;
};

const pageErrors = new WeakMap<Page, Error[]>();

test.beforeEach(async ({ page }) => {
  const errors: Error[] = [];
  pageErrors.set(page, errors);
  page.on("pageerror", (error) => errors.push(error));
});

test.afterEach(async ({ page }) => {
  expect(pageErrors.get(page) ?? []).toEqual([]);
});

async function installMockAPI(page: Page, options: MockAPIOptions = {}) {
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    options.onRequest?.(route);
    if (options.unauthorized) {
      await route.fulfill({
        status: 401,
        json: { error: { code: "unauthenticated", message: "authentication required" } },
      });
      return;
    }

    const url = new URL(request.url());
    const path = url.pathname;
    if (path === options.failPath) {
      await new Promise((resolve) => setTimeout(resolve, 100));
      await route.abort("connectionrefused");
      return;
    }
    const eventStreamMatch = path.match(
      /^\/api\/v1\/runs\/([^/]+)\/events\/stream$/,
    );
    if (request.method() === "GET" && eventStreamMatch) {
      if (options.onEventStream) {
        await options.onEventStream(route);
      } else {
        await route.fulfill({
          contentType: "text/event-stream",
          body: "event: stream_end\ndata: {}\n\n",
        });
      }
      return;
    }
    const logStreamMatch = path.match(
      /^\/api\/v1\/runs\/([^/]+)\/jobs\/([^/]+)\/logs\/stream$/,
    );
    if (request.method() === "GET" && logStreamMatch) {
      if (options.onLogStream) {
        await options.onLogStream(route);
      } else {
        await route.fulfill({
          contentType: "text/event-stream",
          body: "",
        });
      }
      return;
    }
    if (request.method() === "GET" && path === "/api/v1/runs") {
      await route.fulfill({ json: { runs: options.runs ?? [] } });
      return;
    }
    if (request.method() === "GET" && path === "/api/v1/approvals") {
      await route.fulfill({ json: { approvals: [] } });
      return;
    }
    if (request.method() === "GET" && path === "/api/v1/runners") {
      await route.fulfill({
        json: { runners: (options.runners ?? []).map((runner) => ({ ...runnerTemplate, ...runner })) },
      });
      return;
    }
    if (request.method() === "GET" && path === "/api/v1/pipelines") {
      await route.fulfill({ json: { ...pipelinesFixture, pipelines: [] } });
      return;
    }
    if (request.method() === "GET" && path === "/api/v1/queue") {
      await route.fulfill({ json: options.queue ?? {} });
      return;
    }
    const readCrons = () =>
      (typeof options.crons === "function" ? options.crons() : options.crons) ??
      noCronsOverview;
    if (request.method() === "GET" && path === "/api/v1/schedules") {
      await route.fulfill({ json: Object.assign({ upcoming: [] }, readCrons()) });
      return;
    }
    const cronActionMatch = path.match(
      /^\/api\/v1\/schedules\/([^/]+)\/(pause|resume|run)$/,
    );
    if (request.method() === "POST" && cronActionMatch) {
      const [, scheduleID, action] = cronActionMatch;
      options.onCronAction?.(scheduleID, action);
      const schedules = (readCrons().schedules ??
        []) as Record<string, unknown>[];
      const schedule =
        schedules.find((row) => row.id === scheduleID) ?? schedules[0] ?? {};
      await route.fulfill({
        json:
          action === "run"
            ? { run_id: "run_now", schedule, replayed: false }
            : { schedule },
      });
      return;
    }
    const cronDetailMatch = path.match(/^\/api\/v1\/schedules\/([^/]+)$/);
    if (request.method() === "GET" && cronDetailMatch) {
      await route.fulfill(
        options.cronDetail
          ? { json: options.cronDetail }
          : { status: 404, body: "unknown schedule" },
      );
      return;
    }
    if (request.method() === "GET" && path.endsWith("/attempts")) {
      await route.fulfill({ json: { runs: [] } });
      return;
    }
    if (request.method() === "GET" && path.endsWith("/events")) {
      await route.fulfill({ json: [] });
      return;
    }
    if (request.method() === "GET" && path.endsWith("/debug-pauses")) {
      await route.fulfill({ json: { pauses: [] } });
      return;
    }
    const metricsMatch = path.match(
      /^\/api\/v1\/runs\/([^/]+)\/jobs\/([^/]+)\/metrics$/,
    );
    if (request.method() === "GET" && metricsMatch) {
      const [, runID, nodeID] = metricsMatch;
      if (
        options.onNodeMetrics &&
        (await options.onNodeMetrics(route, runID, nodeID))
      ) {
        return;
      }
      await route.fulfill({
        json: options.nodeMetrics?.[runID]?.[nodeID] ?? { points: [] },
      });
      return;
    }
    const stepsMatch = path.match(/^\/api\/v1\/runs\/([^/]+)\/steps$/);
    if (request.method() === "GET" && stepsMatch) {
      if (options.stepsStatus) {
        await route.fulfill({ status: options.stepsStatus, json: { error: { code: "unavailable", message: "steps unavailable" } } });
        return;
      }
      await route.fulfill({ json: wireSteps(options.details?.[stepsMatch[1]]) });
      return;
    }
    const detailMatch = path.match(/^\/api\/v1\/runs\/([^/]+)$/);
    if (request.method() === "GET" && detailMatch) {
      if (options.onDetail && (await options.onDetail(route, detailMatch[1]))) {
        return;
      }
      const detail = options.details?.[detailMatch[1]];
      await route.fulfill(detail ? { json: wireDetail(detail) } : { status: 404, json: {} });
      return;
    }
    const logMatch = path.match(/^\/api\/v1\/runs\/([^/]+)\/jobs\/([^/]+)\/logs$/);
    if (request.method() === "GET" && logMatch) {
      await route.fulfill({
        contentType: "application/x-ndjson",
        body: [
          JSON.stringify({
            ts: "2026-08-27T18:00:00Z",
            level: "info",
            node: "verify",
            event: "node_start",
          }),
          JSON.stringify({
            ts: "2026-08-27T18:00:00.050Z",
            level: "info",
            node: "verify",
            event: "exec_line",
            msg: "PREAMBLE stays outside the tests step",
          }),
          JSON.stringify({
            ts: "2026-08-27T18:00:00.100Z",
            level: "info",
            node: "verify",
            event: "step_start",
            msg: "tests",
          }),
          JSON.stringify({
            ts: "2026-08-27T18:00:00.200Z",
            level: "info",
            node: "verify",
            step: "tests",
            event: "exec_line",
            msg: "PASS dashboard smoke",
          }),
          JSON.stringify({
            ts: "2026-08-27T18:00:01.600Z",
            level: "info",
            node: "verify",
            event: "step_end",
            msg: "tests",
            attrs: { outcome: "success", duration_ms: 1500 },
          }),
          JSON.stringify({
            ts: "2026-08-27T18:00:01.600Z",
            level: "info",
            node: "verify",
            event: "node_end",
            attrs: { outcome: "success", duration_ms: 1600 },
          }),
        ].join("\n"),
      });
      return;
    }
    if (request.method() === "POST" && path.endsWith("/cancel")) {
      await route.fulfill({ json: {} });
      return;
    }
    if (request.method() === "POST" && path.endsWith("/retry")) {
      await route.fulfill({ json: { ...runCreatedFixture, run_id: "run-retry" } });
      return;
    }
    await route.fulfill({ status: 404, json: {} });
  });
}

async function openCollapsedLogFocus(
  page: Page,
  stepID: string | null,
): Promise<void> {
  await page.addInitScript(() => {
    const targetWindow = window as typeof window & {
      __SPARKWING_TEST_SCROLLED_LINES__?: string[];
    };
    targetWindow.__SPARKWING_TEST_SCROLLED_LINES__ = [];
    HTMLElement.prototype.scrollIntoView = function () {
      const line = this.dataset.line;
      if (line) targetWindow.__SPARKWING_TEST_SCROLLED_LINES__?.push(line);
    };
  });
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
  });
  await page.goto("/runs");
  await expect(
    page.locator(`[data-run-id="${finishedRun.id}"]`),
  ).toBeVisible();
  await page.evaluate(
    ({ focusStep }) => {
      sessionStorage.setItem(
        "sparkwing.searchResultFocus",
        JSON.stringify({ nodeID: "verify", stepID: focusStep, line: 2 }),
      );
    },
    { focusStep: stepID },
  );
  await page.goto(`/runs?run=${finishedRun.id}&node=verify`);
}

async function expectExactLineFocus(page: Page): Promise<void> {
  await page.getByRole("button", { name: "Logs", exact: true }).click();
  await expect(
    page
      .locator('[data-step-id="tests"]')
      .getByText("PASS dashboard smoke", { exact: true }),
  ).toBeVisible();
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (
            window as typeof window & {
              __SPARKWING_TEST_SCROLLED_LINES__?: string[];
            }
          ).__SPARKWING_TEST_SCROLLED_LINES__ ?? [],
      ),
    )
    .toContain("2");
}

function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

async function selectRunWhileOlderDetailIsPending(
  page: Page,
  newerDetail: Record<string, unknown> | null,
): Promise<() => Promise<void>> {
  const olderStarted = deferred();
  const olderRelease = deferred();
  const olderDelivered = deferred();
  const newerFinished = deferred();
  let olderFailure: string | null = null;
  await installMockAPI(page, {
    runs: [
      finishedRun,
      newerDetail
        ? runningRun
        : {
            ...runningRun,
            status: "failed",
            finished_at: "2026-08-27T18:06:00Z",
          },
    ],
    details: newerDetail ? { [runningRun.id]: newerDetail } : undefined,
    onDetail: async (route, runID) => {
      if (runID === runningRun.id && !newerDetail) {
        await route.abort("connectionrefused");
        newerFinished.resolve();
        return true;
      }
      if (runID !== finishedRun.id) return false;
      olderStarted.resolve();
      await olderRelease.promise;
      try {
        await route.fulfill({ json: wireDetail(finishedDetail) });
      } catch (error) {
        olderFailure = String(error);
      }
      olderDelivered.resolve();
      return true;
    },
  });
  await page.goto("/runs");
  await page.locator(`[data-run-id="${finishedRun.id}"]`).click();
  await olderStarted.promise;
  await page.locator(`[data-run-id="${runningRun.id}"]`).click();
  if (!newerDetail) await newerFinished.promise;

  return async () => {
    olderRelease.resolve();
    await olderDelivered.promise;
    if (olderFailure) {
      throw new Error(`older detail request was not delivered: ${olderFailure}`);
    }
    await page.evaluate(
      () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
        ),
    );
  };
}

test("renders the empty production dashboard and passes accessibility smoke", async ({
  page,
}) => {
  await installMockAPI(page);
  await page.goto("/");

  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Get started" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Set up a repository" })).toHaveAttribute("href", "/team/github");
  await expect(page.getByRole("link", { name: "Sign in your CLI or connect a machine" })).toHaveAttribute("href", "/team/machines");
  await expect(page.getByRole("link", { name: "Setup docs" })).toHaveAttribute("href", "https://sparkwing.dev/docs/");
  await expect(page.getByText("No completed deploys yet.")).toBeVisible();
  await expect(
    page.getByText("No pending approvals."),
  ).toBeVisible();
  await expect(page.getByRole("link", { name: "Browse runs" })).toHaveCount(2);

  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa"])
    .analyze();
  expect(
    results.violations.filter((violation) =>
      ["serious", "critical"].includes(violation.impact ?? ""),
    ),
  ).toEqual([]);
});

test("the console has one main landmark and a skip link into it", async ({ page }) => {
  await installMockAPI(page);
  await page.goto("/runs");

  await expect(page.getByRole("main")).toHaveCount(1);
  await expect(page.getByRole("banner")).toHaveCount(1);
  await expect(page.getByRole("navigation", { name: "Primary" })).toBeVisible();
  await page.keyboard.press("Tab");
  const skip = page.getByRole("link", { name: "Skip to content" });
  await expect(skip).toBeFocused();
  await expect(skip).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("main")).toBeFocused();
});

test("surfaces controller authentication failures", async ({ page }) => {
  await installMockAPI(page, { unauthorized: true });
  await page.goto("/");

  await expect(page.getByText("You are not signed in", { exact: true })).toBeVisible();
  await expect(page.getByText(/Your sign-in is missing or has expired/)).toBeVisible();
  await expect(page.getByRole("link", { name: "Sign in again" })).toHaveAttribute("href", "/login");
});

const refuse = (page: Page, path: RegExp) =>
  page.route(path, (route) => route.fulfill({ status: 503, body: "store down" }));

test("a refused read shows its failure instead of an empty view", async ({ page }) => {
  const retried = { ...finishedRun, retry_of: "run-earlier" };
  await installMockAPI(page, {
    runs: [retried],
    details: { [retried.id]: finishedDetail },
  });
  await refuse(page, /\/api\/v1\/runs\/[^/]+\/attempts/);
  await refuse(page, /\/api\/v1\/runs\/[^/]+\/jobs\/[^/]+\/logs(\?|$)/);
  await refuse(page, /\/api\/v1\/runs\/[^/]+\/logs\/search/);
  await refuse(page, /\/api\/v1\/(pipelines|runners|trends)(\?|$)/);

  await page.goto(`/runs?run=${retried.id}&node=verify`);
  await expect(page.getByText("attempts unavailable").first()).toBeVisible();
  await page.getByRole("button", { name: "Logs", exact: true }).click();
  await expect(page.getByRole("alert").filter({ hasText: "could not complete this request" })).toBeVisible();
  await expect(page.getByText("No logs captured for this node.")).toHaveCount(0);
  await page.getByPlaceholder("find in run").fill("needle");
  await expect(page.getByText("search failed")).toBeVisible();

  await page.goto("/analytics");
  await expect(page.getByRole("alert").filter({ hasText: "Retrying automatically." })).toBeVisible();
  await expect(page.getByText("Not enough data for trends yet.")).toHaveCount(0);

  await page.goto("/cluster");
  await expect(page.getByRole("alert").filter({ hasText: "Retrying automatically." })).toBeVisible();

  await page.goto("/runs?view=pipelines");
  await expect(page.getByRole("alert").filter({ hasText: "Retrying automatically." })).toBeVisible();
  await expect(page.locator("[data-run-id]").or(page.getByText(retried.pipeline)).first()).toBeVisible();
});

test("a refused detail read names its failure instead of an absence", async ({ page }) => {
  const gate = { id: "gate", status: "approval_pending", deps: [] };
  await installMockAPI(page, {
    runs: [],
    details: { [finishedRun.id]: finishedDetail, [runningRun.id]: { run: runningRun, nodes: [gate] } },
  });
  await refuse(page, /\/api\/v1\/pipelines(\?|$)/);
  await refuse(page, /\/api\/v1\/schedules\/[^/]+$/);
  await refuse(page, /\/api\/v1\/runs\/[^/]+\/(debug-pauses|approvals\/gate)$/);
  await refuse(page, /\/api\/v1\/runs\/[^/]+\/jobs\/[^/]+\/logs\/completeness/);

  await page.goto("/runs?view=pipelines");
  await expect(page.getByText("the list of pipelines could not be read")).toBeVisible();
  await expect(page.getByText("The pipelines registry is empty")).toHaveCount(0);

  await page.goto("/crons?schedule=nightly");
  await expect(page.getByLabel("Schedule detail").getByRole("alert")).toContainText("could not complete this request");
  await expect(page.getByText("That schedule is not on this host.")).toHaveCount(0);

  await page.goto(`/runs?run=${finishedRun.id}&node=verify`);
  await expect(page.getByRole("alert").filter({ hasText: /^Sparkwing could not complete this request/ })).toBeVisible();
  await page.getByRole("button", { name: "Logs", exact: true }).click();
  await expect(page.getByRole("alert").filter({ hasText: "Whether this log is complete could not be checked." })).toBeVisible();
  await expect(page.locator("[data-log-completeness]")).toHaveCount(0);

  await page.goto(`/runs?run=${runningRun.id}`);
  await expect(page.getByRole("alert").filter({ hasText: "could not complete this request" }).first()).toBeVisible();
  await expect(page.getByText("Loading approval...")).toHaveCount(0);
});

const failedRead = { hasText: "could not complete this request" };

test("a refused queue or pricing read is not shown as an idle machine", async ({ page }) => {
  await installMockAPI(page, { queue: wire("queue.json") });
  await refuse(page, /\/api\/v1\/(queue|sizing)$/);

  await page.goto("/queue");
  await expect(page.getByRole("alert").filter(failedRead)).toHaveCount(1);
  await expect(page.getByText("nothing is queued")).toHaveCount(0);

  await page.goto("/capacity");
  await expect(page.getByRole("alert").filter(failedRead)).toHaveCount(2);
  await expect(page.getByText("Daemon not running", { exact: false })).toHaveCount(0);
  await expect(page.getByText("Learned pricing is unavailable here.")).toHaveCount(0);
});

test("the explain panel says why a price has no explanation", async ({ page }) => {
  await installMockAPI(page, { queue: wire("queue.json") });
  await page.route(/\/api\/v1\/sizing$/, (route) => route.fulfill({ json: wire("sizing.json") }));
  await refuse(page, /\/api\/v1\/sizing\/explain/);
  await page.goto("/capacity");
  await page.getByRole("row", { name: /^hello 1\.50/ }).click();
  const panel = page.getByRole("heading", { name: "Show the work" }).locator("xpath=ancestor::*[.//*[@role='alert']][1]");
  await expect(panel.getByRole("alert")).toContainText("could not complete this request");

  await page.route(/\/api\/v1\/sizing\/explain/, (route) => route.fulfill({ status: 404, json: {} }));
  await page.reload();
  await page.getByRole("row", { name: /^hello 1\.50/ }).click();
  await expect(page.getByText("hello has no measured runs left to explain.")).toBeVisible();
});

test("the pricing table and its explanation show what the controller measured", async ({ page }) => {
  await installMockAPI(page, { queue: wire("queue.json") });
  await page.route(/\/api\/v1\/sizing$/, (route) => route.fulfill({ json: wire("sizing.json") }));
  await page.route(/\/api\/v1\/sizing\/explain/, (route) => route.fulfill({ json: wire("sizing-explain.json") }));
  await page.goto("/capacity");
  await expect(page.getByRole("row", { name: /^hello 1\.50 sustained p95 512\.0 MiB 2\.50 \/ 1\.50 3 1m 30s \/ 1m 30s$/ })).toBeVisible();
  await expect(page.getByRole("row", { name: /^fanout 4 cold-start default - - - -$/ })).toBeVisible();
  await page.getByRole("row", { name: /^hello 1\.50/ }).click();
  await expect(page.getByText("from the 3 runs still in its window", { exact: false })).toBeVisible();
  await expect(page.getByRole("cell", { name: "test", exact: true })).toBeVisible();
});

test("a controller without learned pricing says so", async ({ page }) => {
  await installMockAPI(page, { queue: wire("queue.json") });
  await page.route(/\/api\/v1\/sizing$/, (route) => route.fulfill({ status: 422, json: {} }));
  await page.goto("/capacity");
  await expect(page.getByText("Learned pricing is unavailable here.")).toBeVisible();
  await expect(page.getByRole("alert").filter(failedRead)).toHaveCount(0);
});

test("a refused schedule list does not claim the timer is missing", async ({ page }) => {
  await installMockAPI(page, { crons: cronsOverview });
  await refuse(page, /\/api\/v1\/schedules$/);
  await page.goto("/crons");
  await expect(page.getByRole("alert").filter(failedRead)).toBeVisible();
  await expect(page.getByLabel("Cron health")).toHaveCount(0);
});

test("a refused approvals read shows in the navigation and on Home", async ({ page }) => {
  await installMockAPI(page);
  await refuse(page, /\/api\/v1\/approvals$/);
  await page.goto("/");
  await expect(page.getByRole("banner").getByRole("alert")).toHaveText("approvals unavailable");
  await expect(page.getByRole("main").getByRole("alert").filter(failedRead)).toBeVisible();
  await expect(page.getByText("Checking for pending approvals…")).toHaveCount(0);
});

test("a log completeness check that fails is asked again until it answers", async ({ page }) => {
  await page.clock.install();
  await installMockAPI(page, { runs: [finishedRun], details: { [finishedRun.id]: finishedDetail } });
  let checks = 0;
  await page.route(/\/logs\/completeness$/, (route) =>
    ++checks === 1
      ? route.fulfill({ status: 503, body: "store down" })
      : route.fulfill({ json: { state: "cut_off", lines: 1, message: "logs cut off" } }),
  );
  await page.goto(`/runs?run=${finishedRun.id}&node=verify`);
  await page.getByRole("button", { name: "Logs", exact: true }).click();
  await expect.poll(() => checks).toBe(1);
  await expect(page.getByText("could not complete this request")).toBeVisible();
  await page.clock.runFor(10_000);
  await expect(page.locator('[data-log-completeness="cut_off"]')).toContainText("logs cut off");
  await expect(page.getByText("could not complete this request")).toHaveCount(0);
});

for (const path of [
  "/queue", "/capacity", "/secrets", "/invitations", "/device",
  "/account", "/account/sign-ins", "/team", "/team/new",
]) {
  test(`${path} says the team lookup failed and recovers when it answers`, async ({ page }) => {
    await installMockAPI(page);
    let answering = false;
    await page.route(/\/api\/v1\/capabilities$/, (route) =>
      answering
        ? route.fulfill({ json: { mode: "local" } })
        : route.fulfill({ status: 503, body: "store down" }),
    );
    await page.goto(path);
    const main = page.getByRole("main");
    await expect(main).toHaveText(/^Sparkwing could not complete this request\..* Retrying automatically\.$/);
    answering = true;
    await expect(main.getByText("could not complete this request")).toHaveCount(0, { timeout: 15_000 });
  });
}

test("opens a completed run and renders stored node logs", async ({ page }) => {
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
  });
  await page.goto("/runs");

  await page.locator(`[data-run-id="${finishedRun.id}"]`).click();
  await expect(page).toHaveURL(new RegExp(`run=${finishedRun.id}`));
  await expect(page.getByText(`Nodes (1)`, { exact: true })).toBeVisible();
  await page.locator('[data-node-id="verify"]').first().click();
  await page.getByRole("button", { name: /^DAG/ }).click();
  await expect(page.locator('[data-step-id="tests"]')).toBeVisible();
  await page.getByRole("button", { name: "Logs", exact: true }).click();
  const structuredStep = page.locator('[data-step-id="tests"]');
  await expect(structuredStep.getByText("tests", { exact: true })).toBeVisible();
  await expect(structuredStep).toContainText("1.5s");
  await structuredStep.getByRole("button").click();
  await expect(
    structuredStep.getByText("PASS dashboard smoke", { exact: true }),
  ).toBeVisible();
  await expect(
    structuredStep.getByText("PREAMBLE stays outside the tests step", {
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(
    page.getByText("PREAMBLE stays outside the tests step", { exact: true }),
  ).toBeVisible();
});

test("keeps run panes the same size while switching selected runs", async ({ page }) => {
  const nextRun = {
    ...finishedRun,
    id: "run-20260827-next",
    pipeline: "verify-next",
  };
  const nextDetail = {
    ...finishedDetail,
    run: nextRun,
    nodes: [{ ...finishedDetail.nodes[0], id: "next-node" }],
  };
  const nextStarted = deferred();
  const releaseNext = deferred();
  await installMockAPI(page, {
    runs: [finishedRun, nextRun],
    details: { [finishedRun.id]: finishedDetail },
    onDetail: async (route, runID) => {
      if (runID !== nextRun.id) return false;
      nextStarted.resolve();
      await releaseNext.promise;
      await route.fulfill({ json: wireDetail(nextDetail) });
      return true;
    },
  });
  await page.goto("/runs");
  await page.locator(`[data-run-id="${finishedRun.id}"]`).click();
  await expect(page.getByText("Nodes (1)", { exact: true })).toBeVisible();
  // The runs column slides to its open width, and a frame count is no measure of when that ends.
  await page.locator("#runs-column").evaluate((column) =>
    Promise.all(column.getAnimations().map((slide) => slide.finished)),
  );

  await page.evaluate((firstRunID) => {
    const row = document.querySelector(`[data-run-id="${firstRunID}"]`);
    const sidebar = row?.closest("#runs-column");
    const panes = sidebar?.parentElement;
    if (!row || !sidebar || !panes) throw new Error("run panes missing");
    const samples: { sidebar: number; detail: number; row: number }[] = [];
    const state = window as typeof window & {
      __runPaneSamples?: typeof samples;
      __stopRunPaneSamples?: boolean;
    };
    state.__runPaneSamples = samples;
    state.__stopRunPaneSamples = false;
    const sample = () => {
      const detail = panes.lastElementChild;
      samples.push({
        sidebar: sidebar.getBoundingClientRect().width,
        detail: detail === sidebar ? 0 : detail?.getBoundingClientRect().width ?? 0,
        row: row.getBoundingClientRect().height,
      });
      if (!state.__stopRunPaneSamples) requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  }, finishedRun.id);

  await page.locator(`[data-run-id="${nextRun.id}"]`).click();
  await nextStarted.promise;
  await expect.poll(() => page.evaluate(() => (
    window as typeof window & { __runPaneSamples?: unknown[] }
  ).__runPaneSamples?.length ?? 0)).toBeGreaterThan(12);
  releaseNext.resolve();
  await expect(page.getByText("verify-next", { exact: true }).last()).toBeVisible();
  await expect(page.locator('[data-node-id="next-node"]').first()).toBeVisible();
  await expect.poll(() => page.evaluate(() => (
    window as typeof window & { __runPaneSamples?: unknown[] }
  ).__runPaneSamples?.length ?? 0)).toBeGreaterThan(24);
  const samples = await page.evaluate(() => {
    const state = window as typeof window & {
      __runPaneSamples?: { sidebar: number; detail: number; row: number }[];
      __stopRunPaneSamples?: boolean;
    };
    state.__stopRunPaneSamples = true;
    return state.__runPaneSamples ?? [];
  });
  const first = samples[0];
  expect(first.detail).toBeGreaterThan(0);
  for (const sample of samples) {
    expect(sample.sidebar).toBeCloseTo(first.sidebar, 1);
    expect(sample.detail).toBeCloseTo(first.detail, 1);
    expect(sample.row).toBeCloseTo(first.row, 1);
  }
});

test("keeps interval and command resource evidence distinct", async ({
  page,
}) => {
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
    nodeMetrics: {
      [finishedRun.id]: {
        verify: {
          points: [
            {
              ts: "2026-08-27T18:00:02Z",
              cpu_millicores: 750,
              memory_bytes: 500 * 2 ** 20,
            },
            {
              ts: "2026-08-27T18:00:03Z",
              cpu_millicores: 2200,
              memory_bytes: 800 * 2 ** 20,
              cpu_time_nanos: 1_250_000_000,
            },
          ],
        },
      },
    },
  });
  await page.goto(
    `/runs?run=${finishedRun.id}&node=verify&tab=resources`,
  );
  await page.getByRole("button", { name: "Resources", exact: true }).click();

  await expect(page.getByText("Resource evidence", { exact: true })).toBeVisible();
  await expect(page.getByText(/Interval peak CPU:\s*750m/)).toBeVisible();
  await expect(
    page.getByText(/Command peak average CPU:\s*2\.2 CPU/),
  ).toBeVisible();
  await expect(page.getByText(/Command CPU time:\s*1\.25s/)).toBeVisible();
  await expect(page.getByText(/Interval peak memory:\s*500Mi/)).toBeVisible();
  await expect(page.getByText(/Command max RSS:\s*800Mi/)).toBeVisible();
  await expect(page.getByText("1 interval reading", { exact: true })).toBeVisible();
  await expect(page.getByText("1 command report", { exact: true })).toBeVisible();
});

test("shows a job an earlier run settled as memoized in the Resources tab", async ({
  page,
}) => {
  const detail = {
    ...finishedDetail,
    nodes: finishedDetail.nodes.map((node) => ({
      ...node,
      status: "memoized",
      outcome: "memoized",
      duration_ms: 0,
    })),
  };
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: detail },
    onNodeMetrics: async (route) => {
      await route.fulfill({ json: { points: [] } });
      return true;
    },
  });
  await page.goto(`/runs?run=${finishedRun.id}&node=verify`);
  await page.getByRole("button", { name: "Resources", exact: true }).click();

  await expect(
    page.getByText("No resource evidence was recorded for this node."),
  ).toBeVisible();
  await expect(page.getByText("memoized").first()).toBeVisible();
});

test("says resource metrics are unavailable when the metrics endpoint refuses", async ({
  page,
}) => {
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
    onNodeMetrics: async (route) => {
      await route.fulfill({
        status: 503,
        json: { error: { code: "unavailable", message: "metrics unavailable" } },
      });
      return true;
    },
  });
  await page.goto(`/runs?run=${finishedRun.id}&node=verify&tab=resources`);
  await page.getByRole("button", { name: "Resources", exact: true }).click();

  await expect(
    page.getByText("Resource metrics are unavailable for this node."),
  ).toBeVisible();
  await expect(page.getByText("Loading resource evidence…")).toHaveCount(0);
});

test("ignores an older node metrics response after switching runs", async ({
  page,
}) => {
  const newerRun = {
    ...finishedRun,
    id: "run-20260827-newer",
    pipeline: "pre-commit",
  };
  const newerDetail = { ...finishedDetail, run: newerRun };
  const olderStarted = deferred();
  const olderRelease = deferred();
  const olderDelivered = deferred();
  await installMockAPI(page, {
    runs: [finishedRun, newerRun],
    details: {
      [finishedRun.id]: finishedDetail,
      [newerRun.id]: newerDetail,
    },
    onNodeMetrics: async (route, runID) => {
      if (runID === finishedRun.id) {
        olderStarted.resolve();
        await olderRelease.promise;
        await route.fulfill({
          json: {
            points: [
              {
                ts: "2026-08-27T18:00:02Z",
                cpu_millicores: 111,
                memory_bytes: 111 * 2 ** 20,
              },
            ],
          },
        });
        olderDelivered.resolve();
        return true;
      }
      await route.fulfill({
        json: {
          points: [
            {
              ts: "2026-08-27T18:00:02Z",
              cpu_millicores: 2200,
              memory_bytes: 700 * 2 ** 20,
            },
          ],
        },
      });
      return true;
    },
  });
  await page.goto("/runs");
  await page.locator(`[data-run-id="${finishedRun.id}"]`).click();
  await page.getByRole("button", { name: "Resources", exact: true }).click();
  await page.locator('[data-resource-node-id="verify"]').click();
  await olderStarted.promise;

  await page.locator(`[data-run-id="${newerRun.id}"]`).click();
  await page.locator('[data-resource-node-id="verify"]').click();
  await expect(page.getByText(/Interval peak CPU:\s*2\.2 CPU/)).toBeVisible();
  olderRelease.resolve();
  await olderDelivered.promise;
  await page.evaluate(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      ),
  );

  await expect(page.getByText(/Interval peak CPU:\s*2\.2 CPU/)).toBeVisible();
  await expect(page.getByText(/Interval peak CPU:\s*111m/)).toHaveCount(0);
});

test("shows an empty DAG canvas with the error for a run that never planned", async ({
  page,
}) => {
  const refused = {
    id: "run-20260909-003",
    pipeline: "heartbeat",
    status: "failed",
    started_at: "2026-09-09T03:00:00Z",
    finished_at: "2026-09-09T03:00:01Z",
    error:
      "local dispatch: child exec: exit status 1: wingd/client: daemon build differs from this client",
  };
  await installMockAPI(page, {
    runs: [refused],
    details: { [refused.id]: { run: refused, nodes: [] } },
  });
  await page.goto(`/runs?run=${refused.id}`);

  await page.getByRole("button", { name: /^DAG/ }).click();
  const empty = page.getByTestId("dag-empty");
  await expect(empty).toBeVisible();
  await expect(empty).toContainText("No DAG for this run");
  await expect(empty).toContainText("ended before its pipeline planned any nodes");
  await expect(empty).toContainText("daemon build differs from this client");
  await expect(page.getByTestId("plan-failure-hint")).toContainText(
    "sparkwing pipeline plan --pipeline heartbeat",
  );
});

test("explains a historical trigger that ended before dispatch", async ({ page }) => {
  const failed = {
    ...finishedRun,
    status: "failed",
    error: "reaped: trigger consumer finished without dispatching the pipeline",
  };
  await installMockAPI(page, {
    runs: [failed],
    details: { [failed.id]: { run: failed, nodes: [] } },
  });
  await page.goto(`/runs?run=${failed.id}`);
  await expect(page.getByText("No node started. The trigger worker ended before dispatching the pipeline.")).toBeVisible();
  await expect(page.getByText(/Rerun this pipeline/)).toBeVisible();
  await expect(page.getByRole("link", { name: "Fleet" }).last()).toHaveAttribute("href", "/cluster");
  await expect(page.getByText(failed.id, { exact: true }).last()).toBeVisible();
  await page.getByText("Technical error").click();
  await expect(page.getByText(failed.error, { exact: true })).toBeVisible();
});

test("keeps the selected run when an older detail request finishes late", async ({
  page,
}) => {
  const newerDetail = {
    run: runningRun,
    nodes: [
      ...finishedDetail.nodes,
      { id: "package", status: "running", outcome: "", deps: ["verify"] },
    ],
  };
  const finishOlderRequest = await selectRunWhileOlderDetailIsPending(
    page,
    newerDetail,
  );
  await expect(page.getByText("Nodes (2)", { exact: true })).toBeVisible();
  await finishOlderRequest();
  await expect(page.getByText("Nodes (2)", { exact: true })).toBeVisible();
  await expect(page).toHaveURL(new RegExp(`run=${runningRun.id}`));
});

test("does not restore an older run after the new detail request fails", async ({
  page,
}) => {
  const finishOlderRequest = await selectRunWhileOlderDetailIsPending(
    page,
    null,
  );
  await expect(page).toHaveURL(new RegExp(`run=${runningRun.id}`));
  await finishOlderRequest();
  await expect(page.getByText("Nodes (1)", { exact: true })).toHaveCount(0);
  await expect(page).toHaveURL(new RegExp(`run=${runningRun.id}`));
});

test("a deep link to a missing run says so and leads back to the runs", async ({
  page,
}) => {
  await installMockAPI(page, { runs: [finishedRun] });
  await page.goto("/runs?run=run-does-not-exist");

  const notFound = page.getByRole("alert").filter({ hasText: "Run not found" });
  await expect(notFound).toContainText("run-does-not-exist");
  await notFound.getByRole("button", { name: "Back to all runs" }).click();
  await expect(page).not.toHaveURL(/run=/);
  await expect(page.getByText("Run not found")).toHaveCount(0);
  await expect(page.locator(`[data-run-id="${finishedRun.id}"]`)).toBeVisible();
});

test("navigating from a run to a missing run replaces the old detail", async ({
  page,
}) => {
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
  });
  await page.goto(`/runs?run=${finishedRun.id}`);
  await expect(page.getByText("Nodes (1)", { exact: true })).toBeVisible();

  await page.evaluate(() => {
    history.pushState(null, "", "/runs?run=run-does-not-exist");
  });
  const notFound = page.getByRole("alert").filter({ hasText: "Run not found" });
  await expect(notFound).toContainText("run-does-not-exist");
  await expect(page.getByText("Nodes (1)", { exact: true })).toHaveCount(0);
});

test("a run that disappears while open says it is not found", async ({
  page,
}) => {
  const details: Record<string, Record<string, unknown>> = {
    [finishedRun.id]: finishedDetail,
  };
  await page.clock.install();
  await installMockAPI(page, { runs: [finishedRun], details });
  await page.goto(`/runs?run=${finishedRun.id}`);
  await expect(page.getByText("Nodes (1)", { exact: true })).toBeVisible();

  delete details[finishedRun.id];
  await page.clock.runFor(8_000);
  const notFound = page.getByRole("alert").filter({ hasText: "Run not found" });
  await expect(notFound).toContainText(finishedRun.id);
  await expect(page.getByText("Nodes (1)", { exact: true })).toHaveCount(0);
});

test("Analytics keeps its trend range in the URL", async ({ page }) => {
  const requested: string[] = [];
  await installMockAPI(page, {
    onRequest: (route) => {
      const url = new URL(route.request().url());
      if (url.pathname === "/api/v1/trends") {
        requested.push(url.searchParams.get("hours") ?? "");
      }
    },
  });
  await page.goto("/analytics");
  const range = page.getByLabel("Range");
  await expect(range).toHaveValue("3d");
  await expect.poll(() => requested.at(-1)).toBe("72");

  await range.selectOption("7d");
  await expect(page).toHaveURL(/\/analytics\?range=7d$/);
  await expect.poll(() => requested.at(-1)).toBe("168");

  await page.goto("/analytics?range=24h");
  await expect(page.getByLabel("Range")).toHaveValue("24h");
  await expect.poll(() => requested.at(-1)).toBe("24");
});

test("the run list shows progress without reading each running run", async ({ page }) => {
  const details: string[] = [];
  const active = { ...runningRun, jobs_done: 2, jobs_total: 5 };
  await installMockAPI(page, {
    runs: [finishedRun, active],
    details: { [finishedRun.id]: finishedDetail, [active.id]: { ...finishedDetail, run: active } },
    onRequest: (route) => {
      const path = new URL(route.request().url()).pathname;
      if (/^\/api\/v1\/runs\/[^/]+$/.test(path)) details.push(path);
    },
  });
  await page.goto(`/runs?run=${finishedRun.id}`);
  await expect(page.locator(`[data-run-id="${active.id}"]`)).toContainText("2/5");
  expect(details.filter((path) => path.endsWith(active.id))).toEqual([]);
});

test("Analytics never shows an answer for a range the reader left", async ({ page }) => {
  await installMockAPI(page);
  const olderStarted = deferred();
  const olderRelease = deferred();
  const points = (month: string) => [1, 2, 3].map((day) => ({
    bucket: `2026-${month}-0${day}T12:00:00Z`,
    total: 1, passed: 1, failed: 0, avg_dur_ms: 1000, p95_dur_ms: 1000, avg_wait_ms: 0,
  }));
  await page.route(/\/api\/v1\/trends/, async (route) => {
    const hours = new URL(route.request().url()).searchParams.get("hours");
    if (hours === "24") return;
    const older = hours === "72";
    if (older) {
      olderStarted.resolve();
      await olderRelease.promise;
    }
    await route.fulfill({ json: { points: points(older ? "03" : "04") } });
  });
  await page.goto("/analytics");
  await olderStarted.promise;
  await page.getByLabel("Range").selectOption("7d");
  await expect(page.getByText(/^Apr 2/).first()).toBeVisible();
  await expect(page.getByText("Run outcomes", { exact: true })).toBeVisible();

  const delivered = page.waitForResponse((response) => response.url().includes("hours=72"));
  olderRelease.resolve();
  await (await delivered).finished();
  await page.evaluate(() => new Promise<void>((done) => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
  await expect(page.getByText(/^Mar 2/)).toHaveCount(0);
  await expect(page.getByText(/^Apr 2/).first()).toBeVisible();

  await page.getByLabel("Range").selectOption("24h");
  await expect(page.getByText("Loading trends…")).toBeVisible();
  await expect(page.getByText(/^Apr 2/)).toHaveCount(0);
});

test("Home compares with the old period until the longer history arrives", async ({ page }) => {
  await installMockAPI(page);
  const longerStarted = deferred();
  const longerRelease = deferred();
  const finishedAgo = (id: string, days: number) => ({
    ...finishedRun, id, started_at: isoFromNow(-days * 86_400_000 - 60_000), finished_at: isoFromNow(-days * 86_400_000),
  });
  const recent = [finishedAgo("recent", 2), finishedAgo("week-old", 9)];
  let fail = false;
  await page.route(/\/api\/v1\/runs\?/, async (route) => {
    const hours = parseInt(new URL(route.request().url()).searchParams.get("since") ?? "0", 10);
    if (hours <= 24 * 30) return route.fulfill({ json: { runs: recent } });
    longerStarted.resolve();
    await longerRelease.promise;
    if (fail) return route.fulfill({ status: 500, json: {} });
    return route.fulfill({ json: { runs: [...recent, finishedAgo("month-old", 32), finishedAgo("month-older", 33)] } });
  });
  await page.goto("/");
  const deploys = page.getByText("Deploys (7d)", { exact: true }).locator("..");
  await expect(deploys).toContainText("1w ago");
  const compared = await deploys.innerText();

  fail = true;
  await page.getByRole("button", { name: "30d ago" }).click();
  await longerStarted.promise;
  expect(await deploys.innerText()).toBe(compared);
  longerRelease.resolve();
  await expect(page.getByRole("alert").filter({ hasText: "Retrying automatically." })).toBeVisible();
  expect(await deploys.innerText()).toBe(compared);

  fail = false;
  await page.getByRole("button", { name: "1w ago" }).click();
  await page.getByRole("button", { name: "30d ago" }).click();
  await expect(deploys).toContainText("30d ago");
  await expect(deploys).toContainText("50%");
});

test("the Pipelines view filters pipelines whose runs are not loaded", async ({ page }) => {
  await installMockAPI(page, { runs: [finishedRun, { ...runningRun, status: "failed" }] });
  const lastRun = (name: string, last_status: string) => ({ name, last_status, last_run_at: isoFromNow(-3 * 86_400_000 - 60_000) });
  await page.route(/\/api\/v1\/pipelines/, (route) => route.fulfill({
    json: { ...pipelinesFixture, pipelines: [
      lastRun("deploy-production", "success"), lastRun("pre-commit", "failed"), lastRun("old-green", "success"), lastRun("old-red", "failed"),
    ] },
  }));
  const names = ["deploy-production", "pre-commit", "old-green", "old-red"];
  const card = (name: string) => page.getByRole("button", { name: new RegExp(`\\b${name}\\b.*runs?\\b`) });
  await page.goto("/runs?view=pipelines");
  await expect(card("old-green")).toContainText("3d ago");
  await expect(card("old-red")).toBeVisible();
  await expect(page.getByText("never run")).toHaveCount(0);

  await page.goto("/runs?view=pipelines&status=failed");
  await expect.poll(async () => {
    const cards = await page.getByRole("button", { name: /runs?\b/ }).allInnerTexts();
    return names.filter((name) => cards.some((text) => text.includes(name)));
  }).toEqual(["pre-commit", "old-red"]);

  await page.goto("/runs?view=pipelines&pipeline=absent");
  await expect(page.getByText("No pipelines match the current filter.")).toBeVisible();
});

test("the Pipelines view says where its list and failed count come from", async ({ page }) => {
  await installMockAPI(page, { runs: [{ ...finishedRun, status: "cancelled" }] });
  await page.goto("/runs?view=pipelines");
  await expect(page.getByRole("button", { name: /deploy-production.*runs?\b/ })).toBeVisible();
  await page.getByText("all pipelines", { exact: true }).hover();
  await expect(page.getByText("Pipelines with a run, trigger or schedule", { exact: true })).toBeVisible();
  await page.getByText("failed", { exact: true }).first().hover();
  await expect(page.getByText("Runs that finished with a failure", { exact: true })).toBeVisible();
  await expect(page.getByText("pipelines.yaml")).toHaveCount(0);
});

test("run cards expose names, status, selection and keyboard activation", async ({
  page,
}) => {
  await installMockAPI(page, {
    runs: [finishedRun, runningRun],
    details: { [finishedRun.id]: finishedDetail },
  });
  await page.goto("/runs");

  const list = page.getByRole("list", { name: "Runs" });
  await expect(list.getByRole("listitem")).toHaveCount(2);
  const open = list.getByRole("button", {
    name: /^Run sparkwing-dev\/sparkwing \/ deploy-production \/ main \/ .* \/ success$/,
  });
  await expect(open).toHaveAttribute("aria-pressed", "false");
  await expect(
    list.getByRole("checkbox", { name: /^Select sparkwing-dev\/sparkwing \/ pre-commit .* running for bulk actions$/ }),
  ).toBeVisible();
  const axe = await new AxeBuilder({ page }).include('[role="list"][aria-label="Runs"]').analyze();
  expect(axe.violations.map((violation) => violation.id)).toEqual([]);

  await open.focus();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`run=${finishedRun.id}`));
  await expect(open).toHaveAttribute("aria-pressed", "true");
  await expect(open).toBeFocused();
  await page.keyboard.press("Space");
  await expect(page).not.toHaveURL(/run=/);
  await expect(open).toHaveAttribute("aria-pressed", "false");
});

test("the Pipelines view waits for a slow answer before asking again", async ({ page }) => {
  await installMockAPI(page, { runs: [finishedRun] });
  const answer = deferred();
  let asked = 0;
  await page.route(/\/api\/v1\/pipelines/, async (route) => {
    asked++;
    await answer.promise;
    await route.fulfill({ json: { ...pipelinesFixture, pipelines: [] } });
  });
  await page.clock.install();
  await page.goto("/runs?view=pipelines");
  await expect.poll(() => asked).toBe(1);
  await page.clock.runFor(6_000);
  await page.evaluate(() => fetch("/api/v1/marker"));
  expect(asked).toBe(1);

  answer.resolve();
  await expect(page.getByRole("button", { name: /deploy-production.*runs?\b/ })).toBeVisible();
  await page.clock.runFor(5_000);
  await expect.poll(() => asked).toBe(2);
});

test("an open run waits for a slow answer before its timer asks again", async ({ page }) => {
  const answer = deferred();
  let asked = 0;
  await installMockAPI(page, {
    runs: [finishedRun],
    onDetail: async (route) => {
      asked++;
      await answer.promise;
      await route.fulfill({ json: wireDetail(finishedDetail) });
      return true;
    },
  });
  await page.clock.install();
  await page.goto(`/runs?run=${finishedRun.id}`);
  await expect.poll(() => asked).toBe(1);
  await page.clock.runFor(9_000);
  await page.evaluate(() => fetch("/api/v1/marker"));
  expect(asked).toBe(1);

  answer.resolve();
  await expect(page.getByText("Nodes (1)", { exact: true })).toBeVisible();
  await page.clock.runFor(8_000);
  await expect.poll(() => asked).toBe(2);
});

test("opens a selected DAG step when logs mount", async ({ page }) => {
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
  });
  await page.goto(`/runs?run=${finishedRun.id}`);

  await page.locator('[data-node-id="verify"]').first().click();
  await page.getByRole("button", { name: /^DAG/ }).click();
  const dagStep = page.locator('[data-step-id="tests"]');
  await expect(dagStep).toBeVisible();
  await dagStep.click();
  await page.getByRole("button", { name: "Logs", exact: true }).click();

  await expect(
    page
      .locator('[data-step-id="tests"]')
      .getByText("PASS dashboard smoke", { exact: true }),
  ).toBeVisible();
});

test("DAG job nodes show one progress segment per step without moving", async ({
  page,
}) => {
  // "pending" is a status the console does not know, so it reads as not started.
  const step = (id: string, status = "pending") => ({ id, status });
  const gateSteps = [step("a", "passed"), step("b", "passed"), step("c", "running"), step("d")];
  const detail = {
    run: runningRun,
    nodes: [
      {
        id: "gate",
        status: "running",
        outcome: "",
        deps: [],
        started_at: "2026-08-27T18:05:00Z",
        work: { steps: gateSteps },
      },
      {
        id: "matrix",
        status: "running",
        outcome: "",
        deps: [],
        started_at: "2026-08-27T18:05:00Z",
        work: {
          steps: Array.from({ length: 60 }, (_, i) => step(`m${i}`, i < 45 ? "passed" : undefined)),
        },
      },
    ],
  };
  let release: (() => void) | undefined;
  const advanced = new Promise<void>((resolve) => {
    release = resolve;
  });
  await installMockAPI(page, {
    runs: [runningRun],
    details: { [runningRun.id]: detail },
    onEventStream: async (route) => {
      await advanced;
      await route.fulfill({
        contentType: "text/event-stream",
        body: `event: job_started\ndata: ${JSON.stringify({ run_id: runningRun.id, seq: 2, node_id: "gate", kind: "job_started" })}\n\nevent: stream_end\ndata: {}\n\n`,
      });
    },
  });
  await page.goto(`/runs?run=${runningRun.id}`);
  await page.getByRole("button", { name: /^DAG/ }).click();

  const gate = page.locator('g[data-node-id="gate"]');
  const bar = gate.getByTestId("step-progress");
  const segments = bar.locator("[data-step-segment]");
  await expect(segments).toHaveCount(4);
  await expect(bar).toHaveAttribute("data-mode", "segments");
  await expect(bar).toHaveAttribute("aria-label", "2 of 4 steps succeeded, 1 running, 1 pending");
  expect(await segments.evaluateAll((els) => els.map((el) => el.getAttribute("data-step-state")))).toEqual([
    "succeeded",
    "succeeded",
    "running",
    "pending",
  ]);
  const fills = await segments.evaluateAll((els) => els.map((el) => el.getAttribute("fill")));
  expect(fills[0]).toBe(fills[1]);
  expect(new Set(fills).size).toBe(3);

  const running = segments.nth(2);
  const box = (await running.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await expect(page.getByText("c · running", { exact: true })).toBeVisible();
  await page.mouse.move(0, 0);

  const nodeBox = await gate.locator("rect").first().boundingBox();
  const barBox = await bar.boundingBox();

  const matrix = page.locator('g[data-node-id="matrix"]').getByTestId("step-progress");
  await expect(matrix).toHaveAttribute("data-mode", "proportional");
  await expect(matrix).toHaveAttribute("aria-label", "45 of 60 steps succeeded, 15 pending");
  await expect(matrix.locator("[data-step-run]")).toHaveCount(2);
  const matrixBar = (await matrix.boundingBox())!;
  const matrixNode = (await page.locator('g[data-node-id="matrix"] rect').first().boundingBox())!;
  expect(matrixBar.x + matrixBar.width).toBeLessThanOrEqual(matrixNode.x + matrixNode.width);

  gateSteps[2] = step("c", "failed");
  gateSteps[3] = step("d", "running");
  release?.();
  await expect(bar).toHaveAttribute("aria-label", "2 of 4 steps succeeded, 1 running, 1 failed");
  expect(await segments.evaluateAll((els) => els.map((el) => el.getAttribute("data-step-state")))).toEqual([
    "succeeded",
    "succeeded",
    "failed",
    "running",
  ]);
  expect(await gate.locator("rect").first().boundingBox()).toEqual(nodeBox);
  expect(await bar.boundingBox()).toEqual(barBox);

  const listBar = page.locator('div[data-node-id="gate"]').getByTestId("step-progress");
  await expect(listBar.locator("[data-step-segment]")).toHaveCount(4);
});

test("focuses an exact line after expanding its selected step", async ({
  page,
}) => {
  await openCollapsedLogFocus(page, "tests");
  await expectExactLineFocus(page);
});

test("focuses an exact line without a selected step", async ({ page }) => {
  await openCollapsedLogFocus(page, null);
  await expectExactLineFocus(page);
});

test("memoized run pills follow URL filter state and toggle from it", async ({
  page,
}) => {
  await installMockAPI(page, { runs: [finishedRun] });
  await page.goto("/runs");

  const row = page.locator(`[data-run-id="${finishedRun.id}"]`);
  const pipelinePill = row
    .locator("span.cursor-pointer")
    .filter({ hasText: finishedRun.pipeline });
  await expect(pipelinePill).not.toHaveClass(/decoration-2/);

  await pipelinePill.click();
  await page
    .getByRole("button", {
      name: `+ filter to ${finishedRun.pipeline}`,
      exact: true,
    })
    .click();
  await expect(page).toHaveURL(/(?:\?|&)pipeline=deploy-production(?:&|$)/);
  await expect(pipelinePill).toHaveClass(/decoration-2/);

  await pipelinePill.click();
  await page
    .getByRole("button", {
      name: `✓ included ${finishedRun.pipeline}`,
      exact: true,
    })
    .click();
  await expect
    .poll(() => new URL(page.url()).searchParams.get("pipeline"))
    .toBeNull();
  await expect(pipelinePill).not.toHaveClass(/decoration-2/);
});

test("auto-expands the pipeline that owns a selected run", async ({ page }) => {
  await installMockAPI(page, { runs: [finishedRun] });
  await page.goto(`/runs?view=pipelines&run=${finishedRun.id}`);

  await expect(page.getByRole("heading", { name: "Pipelines" })).toBeVisible();
  await expect(
    page.locator(`[data-run-id="${finishedRun.id}"]`),
  ).toBeVisible();
  await expect
    .poll(() => new URL(page.url()).searchParams.get("exp"))
    .toBe("sparkwing/deploy-production");
});

test("run rows keep their height while the detail pane closes", async (
  { page },
  testInfo,
) => {
  const runs = Array.from({ length: 5 }, (_, index) => ({
    ...finishedRun,
    id: `run-collapse-${index}`,
    pipeline: `long-pipeline-name-${index}`,
    error: "A failed run with a long error message that should take up space in the full activity row layout when the detail pane closes, including additional context for the operator to inspect",
  }));
  await installMockAPI(page, {
    runs,
    details: Object.fromEntries(
      runs.map((run) => [run.id, { ...finishedDetail, run }]),
    ),
  });
  await page.goto("/runs");
  const rows = page.locator("[data-run-id]");
  await expect(rows).toHaveCount(runs.length);
  await rows.first().click();
  await expect(page).toHaveURL(/run=run-collapse-0/);
  await expect
    .poll(() =>
      rows
        .first()
        .evaluate((row) => row.closest("#runs-column")!.getBoundingClientRect().width),
    )
    .toBe(208);

  // Start sampling before the click so the first transition frame is included.
  const capture = page.evaluate(async () => {
    const row = document.querySelector<HTMLElement>('[data-run-id="run-collapse-0"]')!;
    const heights: { height: number; width: number; pane: number }[] = [];
    for (let frame = 0; frame < 45; frame++) {
      await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
      heights.push({
        height: row.getBoundingClientRect().height,
        width: row.getBoundingClientRect().width,
        pane: row.closest("#runs-column")!.getBoundingClientRect().width,
      });
    }
    return heights;
  });
  await rows.first().click();
  const samples = await capture;
  await testInfo.attach("detail-close-row-heights.json", {
    body: JSON.stringify(samples),
    contentType: "application/json",
  });
  expect(Math.max(...samples.map((sample) => sample.height))).toBeLessThanOrEqual(
    samples.at(-1)!.height + 2,
  );
  await expect(rows.first().locator(".grid").first()).toBeVisible();

  await page.emulateMedia({ reducedMotion: "reduce" });
  await rows.first().click();
  await expect
    .poll(() =>
      rows
        .first()
        .evaluate((row) => row.closest("#runs-column")!.getBoundingClientRect().width),
    )
    .toBe(208);
  await rows.first().click();
  await expect(rows.first().locator(".grid").first()).toBeVisible();
});

test("runs and nodes collapse into selectable rails and remember the viewer's choice", async ({ page }) => {
  await page.setViewportSize({ width: 1000, height: 800 });
  await installMockAPI(page, {
    runs: [runningRun, finishedRun],
    details: {
      [runningRun.id]: {
        run: runningRun,
        nodes: [
          { id: "compile", status: "success", outcome: "success", started_at: "2026-08-27T18:00:00Z", finished_at: "2026-08-27T18:00:01.200Z" },
          { id: "publish", status: "running", outcome: "" },
        ],
      },
      [finishedRun.id]: finishedDetail,
    },
  });
  await page.goto(`/runs?run=${runningRun.id}`);

  const runsRail = page.getByLabel("Runs rail");
  const nodesRail = page.getByLabel("Nodes rail");
  await expect(runsRail.locator("[data-rail-id]")).toHaveCount(2);
  await expect(nodesRail.locator("[data-rail-id]")).toHaveCount(2);
  await expect.poll(() => runsRail.evaluate((rail) => rail.parentElement!.parentElement!.getBoundingClientRect().width)).toBe(32);
  await expect.poll(() => nodesRail.evaluate((rail) => rail.parentElement!.getBoundingClientRect().width)).toBe(32);
  await expect(runsRail.locator('[data-rail-id="run-20260827-002"]')).toHaveAttribute("aria-pressed", "true");
  await expect(runsRail.locator("[data-rail-id]").first()).toHaveAttribute("aria-label", /sparkwing-dev\/sparkwing.*pre-commit.*main.*2026/);
  await runsRail.locator('[data-rail-id="run-20260827-001"]').hover();
  await expect(page.getByRole("tooltip")).toContainText("deploy-production");
  await nodesRail.locator('[data-rail-id="compile"]').hover();
  await expect(page.getByRole("tooltip")).toContainText("compile · 1.2s");
  await runsRail.locator('[data-rail-id="run-20260827-001"]').click();
  await expect(page).toHaveURL(/run=run-20260827-001/);
  await nodesRail.locator('[data-rail-id="verify"]').click();
  await expect(page).toHaveURL(/node=verify/);
  await expect(nodesRail.locator('[data-rail-id="verify"]')).toHaveAttribute("aria-pressed", "true");

  await page.getByRole("button", { name: "Expand Runs and Nodes" }).click();
  await expect(runsRail).toHaveCount(0);
  await expect(nodesRail).toHaveCount(0);
  await expect(page.locator('[data-run-id="run-20260827-001"]')).toBeVisible();
  await expect.poll(async () => [
    await page.locator("#runs-column").evaluate((pane) => pane.getBoundingClientRect().width),
    await page.locator("#nodes-column").evaluate((pane) => pane.getBoundingClientRect().width),
  ]).toEqual([208, 208]);
  const collapseRuns = page.getByRole("button", { name: "Collapse Runs" });
  await expect(collapseRuns).toHaveAttribute("title", "Collapse Runs");
  await expect(collapseRuns.locator("svg")).toBeVisible();
  await expect(collapseRuns).toHaveText("");
  await collapseRuns.press("Enter");
  await expect(runsRail.locator("[data-rail-id]")).toHaveCount(2);
  await expect(nodesRail).toHaveCount(0);
  await expect.poll(() => page.locator("#nodes-column").evaluate((pane) => pane.getBoundingClientRect().width)).toBe(208);
  await expect(runsRail.locator('[data-rail-id="run-20260827-001"]')).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByText("Nodes (1)", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Collapse Nodes" }).click();
  await expect(nodesRail.locator("[data-rail-id]")).toHaveCount(1);
  await expect(nodesRail.locator('[data-rail-id="verify"]')).toHaveAttribute("aria-pressed", "true");
  await page.getByRole("button", { name: "Expand Runs and Nodes" }).click();
  await expect(runsRail).toHaveCount(0);
  await expect(nodesRail).toHaveCount(0);
  await expect(page).toHaveURL(/run=run-20260827-001/);
  await expect(page).toHaveURL(/node=verify/);
  await page.reload();
  await expect(page.locator("#nodes-column")).toBeVisible();
  await expect(runsRail).toHaveCount(0);
  await expect(nodesRail).toHaveCount(0);
});

test("runs columns follow the viewport until the viewer chooses a width", async ({ page }) => {
  await page.setViewportSize({ width: 1300, height: 800 });
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
  });
  await page.goto(`/runs?run=${finishedRun.id}`);
  const tab = page.getByRole("button", { name: "Activity" });
  const tabY = await tab.evaluate((element) => element.getBoundingClientRect().top);
  await expect(page.getByLabel("Runs rail")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Collapse Runs" })).toBeVisible();

  await page.setViewportSize({ width: 1000, height: 800 });
  await expect(page.getByLabel("Runs rail")).toBeVisible();
  expect(await tab.evaluate((element) => element.getBoundingClientRect().top)).toBe(tabY);
  await page.getByRole("button", { name: "Expand Runs and Nodes" }).click();
  await expect(page.getByLabel("Runs rail")).toHaveCount(0);
  await page.setViewportSize({ width: 900, height: 800 });
  await expect(page.getByLabel("Runs rail")).toHaveCount(0);
});

test("starting a run from the middle pane state keeps Nodes expanded", async ({ page }) => {
  await page.setViewportSize({ width: 1300, height: 800 });
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
  });
  await page.goto(`/runs?run=${finishedRun.id}`);
  await expect(page.getByText("Nodes (1)", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Collapse Runs" }).click();
  await expect(page.getByLabel("Runs rail")).toBeVisible();
  await expect(page.getByLabel("Nodes rail")).toHaveCount(0);
  await page.getByRole("button", { name: "+ Start a run" }).click();
  const dialog = page.getByRole("dialog", { name: "Start a run" });
  await expect(dialog).toBeVisible();
  await expect(page.getByLabel("Runs rail")).toBeVisible();
  await expect(page.getByLabel("Nodes rail")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(page.getByText("Nodes (1)", { exact: true })).toBeVisible();
  await expect.poll(() => page.locator("#nodes-column").evaluate((pane) => pane.getBoundingClientRect().width)).toBe(208);
});

test("Tab leaves focused Runs and Nodes panes without changing detail tabs", async ({ page }) => {
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: finishedDetail },
  });
  await page.goto(`/runs?run=${finishedRun.id}`);
  const summary = page.locator('[data-tab-key="summary"]');
  await expect(summary).toHaveClass(/border-cyan-400/);
  for (const [name, key] of [["Runs pane", "Tab"], ["Nodes pane", "Shift+Tab"]] as const) {
    const pane = page.getByLabel(name);
    await pane.focus();
    await page.keyboard.press(key);
    await expect(summary).toHaveClass(/border-cyan-400/);
    expect(await pane.evaluate((element) => document.activeElement === element)).toBe(false);
  }
});

test("Runs and Nodes show slim scroll thumbs during keyboard scrolling", async ({ page }) => {
  await page.setViewportSize({ width: 1300, height: 600 });
  const runs = Array.from({ length: 40 }, (_, index) => ({
    ...finishedRun,
    id: `run-scroll-${index}`,
    started_at: isoFromNow(-index * 60_000),
  }));
  const nodes = Array.from({ length: 40 }, (_, index) => ({
    id: `node-${index}`,
    status: "success",
    outcome: "success",
    duration_ms: 1000,
  }));
  await installMockAPI(page, {
    runs,
    details: { [runs[0].id]: { run: runs[0], nodes } },
  });
  await page.goto(`/runs?run=${runs[0].id}`);

  for (const pane of [page.getByLabel("Runs pane"), page.getByLabel("Nodes pane")]) {
    await expect(pane).toHaveAttribute("data-scrolling", "false");
    const before = await pane.evaluate((element) => ({
      width: element.clientWidth,
      top: element.scrollTop,
      color: getComputedStyle(element).getPropertyValue("scrollbar-color"),
    }));
    await pane.focus();
    await page.keyboard.press("PageDown");
    await expect.poll(() => pane.evaluate((element) => element.scrollTop)).toBeGreaterThan(before.top);
    await expect(pane).toHaveAttribute("data-scrolling", "true");
    await expect(pane).toBeFocused();
    const active = await pane.evaluate((element) => ({
      width: element.clientWidth,
      color: getComputedStyle(element).getPropertyValue("scrollbar-color"),
    }));
    expect(active.width).toBe(before.width);
    expect(active.color).not.toBe(before.color);
    await expect(pane).toHaveAttribute("data-scrolling", "false", { timeout: 3000 });
    await expect.poll(() => pane.evaluate((element) => getComputedStyle(element).getPropertyValue("scrollbar-color"))).toBe(before.color);
  }
});

test("renders live structured node logs", async ({ page }) => {
  let requestedFormat = "";
  const runningDetail = {
    ...finishedDetail,
    run: runningRun,
    nodes: finishedDetail.nodes.map((node) => ({
      ...node,
      status: "running",
      outcome: "",
      finished_at: undefined,
    })),
  };
  await installMockAPI(page, {
    runs: [runningRun],
    details: { [runningRun.id]: runningDetail },
    onLogStream: async (route) => {
      requestedFormat =
        new URL(route.request().url()).searchParams.get("format") ?? "";
      if (requestedFormat !== "ndjson") {
        await route.fulfill({
          contentType: "text/event-stream",
          body: "data: ANSI PREAMBLE: structured event envelopes were pretty-rendered\n\n",
        });
        return;
      }
      const body = [
        JSON.stringify({
          ts: "2026-08-27T18:05:00Z",
          level: "info",
          node: "verify",
          event: "node_start",
        }),
        JSON.stringify({
          ts: "2026-08-27T18:05:00.050Z",
          level: "info",
          node: "verify",
          event: "exec_line",
          msg: "LIVE PREAMBLE stays outside the tests step",
        }),
        JSON.stringify({
          ts: "2026-08-27T18:05:00Z",
          level: "info",
          node: "verify",
          event: "step_start",
          msg: "tests",
        }),
        JSON.stringify({
          ts: "2026-08-27T18:05:00.100Z",
          level: "info",
          node: "verify",
          step: "tests",
          event: "exec_line",
          msg: "LIVE dashboard smoke",
        }),
      ].join("\n");
      await route.fulfill({
        contentType: "text/event-stream",
        body: body
          .split("\n")
          .map((line) => `data: ${line}\n\n`)
          .join("") + "event: stream_end\ndata: {}\n\n",
      });
    },
  });
  await page.goto(`/runs?run=${runningRun.id}`);
  await page.locator('[data-node-id="verify"]').first().click();
  await page.getByRole("button", { name: "Logs", exact: true }).click();

  const structuredStep = page.locator('[data-step-id="tests"]');
  await expect.poll(() => requestedFormat).toBe("ndjson");
  await expect(structuredStep.getByText("tests", { exact: true })).toBeVisible();
  await expect(
    structuredStep.getByText("LIVE dashboard smoke", { exact: true }),
  ).toBeVisible();
  await expect(
    structuredStep.getByText("LIVE PREAMBLE stays outside the tests step", {
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(
    page.getByText("LIVE PREAMBLE stays outside the tests step", { exact: true }),
  ).toBeVisible();
  await expect(page.getByText(/ANSI PREAMBLE/)).toHaveCount(0);
  await expect(page.getByText(/\"event\":\"step_start\"/)).toHaveCount(0);
});

test("a dropped live log says so, resumes where it stopped and ends once", async ({ page }) => {
  const asked: (string | string[] | null)[] = [];
  const finish = deferred();
  const line = (id: string, msg: string) =>
    `id: ${id}\ndata: ${JSON.stringify({ ts: "2026-08-27T18:05:00Z", level: "info", node: "verify", event: "exec_line", msg })}\n\n`;
  // A real server, because a mocked route does not see the Last-Event-ID a browser sends.
  const dashboard = await startStaticDashboard(async (request, response) => {
    if (!request.url?.includes("/logs/stream")) return false;
    asked.push(request.headers["last-event-id"] ?? null);
    if (asked.length > 1) await finish.promise;
    response.writeHead(200, { "Content-Type": "text/event-stream" });
    response.end(asked.length === 1
      ? `retry: 50\n\n${line("one", "before the drop")}`
      : `${line("two", "after the drop")}event: stream_end\ndata: {}\n\n`);
    return true;
  });
  try {
    await installMockAPI(page, {
      runs: [runningRun],
      details: { [runningRun.id]: {
        ...finishedDetail,
        run: runningRun,
        nodes: finishedDetail.nodes.map((node) => ({ ...node, status: "running", outcome: "", finished_at: undefined })),
      } },
      onLogStream: (route) => route.continue(),
    });
    await page.goto(`${dashboard.origin}/runs?run=${runningRun.id}`);
    await page.locator('[data-node-id="verify"]').first().click();
    await page.getByRole("button", { name: "Logs", exact: true }).click();
    await page.getByRole("button", { name: "inline", exact: true }).click();

    await expect(page.getByText("before the drop", { exact: true })).toBeVisible();
    const notice = page.getByText(/Live log interrupted/);
    await expect(notice).toBeVisible();
    finish.resolve();
    await expect(page.getByText("after the drop", { exact: true })).toBeVisible();
    await expect(notice).toHaveCount(0);
    await expect(page.getByText("before the drop", { exact: true })).toHaveCount(1);
    // Ten retry delays: long enough for a stream left open to ask again.
    await page.waitForTimeout(500);
    expect(asked).toEqual([null, "one"]);
  } finally {
    await dashboard.close();
  }
});

test("resumes the run event stream after a disconnect", async ({ page }) => {
  const completedDetail: Record<string, unknown> = {
    ...finishedDetail,
    run: {
      ...runningRun,
      status: "success",
      finished_at: "2026-08-27T18:06:30Z",
    },
  };
  const runningDetail: Record<string, unknown> = {
    ...finishedDetail,
    run: runningRun,
    nodes: finishedDetail.nodes.map((node) => ({
      ...node,
      status: "running",
      outcome: "",
      finished_at: undefined,
    })),
  };
  const observed = {
    connections: 0,
    lastEventIDs: [] as (string | null)[],
    detailRequests: 0,
    detailRequestsAtReconnect: 0,
    resumed: false,
  };
  let baselineReady: (() => void) | undefined;
  const baseline = new Promise<void>((resolve) => {
    baselineReady = resolve;
  });
  const dashboard = await startStaticDashboard(async (request, response) => {
    const url = new URL(request.url ?? "/", "http://localhost");
    if (!url.pathname.startsWith("/api/v1/")) return false;

    const sendJSON = (body: unknown, status = 200) => {
      response.writeHead(status, { "Content-Type": "application/json" });
      response.end(JSON.stringify(body));
    };
    if (url.pathname === "/api/v1/runs") {
      sendJSON({ runs: [] });
      return true;
    }
    if (url.pathname === "/api/v1/pipelines") {
      sendJSON({ ...pipelinesFixture, pipelines: [] });
      return true;
    }
    if (url.pathname === "/api/v1/approvals") {
      sendJSON({ approvals: [] });
      return true;
    }
    if (url.pathname.endsWith("/attempts")) {
      sendJSON({ runs: [] });
      return true;
    }
    if (url.pathname.endsWith("/events")) {
      sendJSON([]);
      return true;
    }
    if (url.pathname.endsWith("/debug-pauses")) {
      sendJSON({ pauses: [] });
      return true;
    }
    if (url.pathname === `/api/v1/runs/${runningRun.id}`) {
      observed.detailRequests++;
      if (observed.detailRequests >= 2) baselineReady?.();
      sendJSON(wireDetail(observed.resumed ? completedDetail : runningDetail));
      return true;
    }
    if (
      url.pathname === `/api/v1/runs/${runningRun.id}/events/stream`
    ) {
      observed.connections++;
      const lastEventID = request.headers["last-event-id"];
      observed.lastEventIDs.push(
        typeof lastEventID === "string" ? lastEventID : null,
      );
      response.writeHead(200, {
        "Cache-Control": "no-cache",
        "Content-Type": "text/event-stream",
      });
      if (observed.connections === 1) {
        response.write(
          [
            "retry: 100",
            "id: 41",
            "event: job_started",
            `data: ${JSON.stringify({
              run_id: runningRun.id,
              seq: 41,
              node_id: "verify",
              kind: "job_started",
              ts: "2026-08-27T18:05:00Z",
            })}`,
            "",
            "",
          ].join("\n"),
        );
        await baseline;
        response.end();
        return true;
      }
      observed.detailRequestsAtReconnect = observed.detailRequests;
      if (lastEventID !== "41") {
        response.end();
        return true;
      }
      observed.resumed = true;
      response.end(
        [
          "id: 42",
          "event: job_succeeded",
          `data: ${JSON.stringify({
            run_id: runningRun.id,
            seq: 42,
            node_id: "verify",
            kind: "job_succeeded",
            ts: "2026-08-27T18:05:01Z",
          })}`,
          "",
          "id: 43",
          "event: stream_end",
          `data: ${JSON.stringify({
            run_id: runningRun.id,
            seq: 43,
            kind: "stream_end",
          })}`,
          "",
          "",
        ].join("\n"),
      );
      return true;
    }
    sendJSON({}, 404);
    return true;
  });
  try {
    await page.clock.install();
    await page.clock.pauseAt(Date.now() + 1_000);
    await page.goto(`${dashboard.origin}/runs?run=${runningRun.id}`);

    await expect.poll(() => observed.connections).toBe(2);
    expect(observed.lastEventIDs).toEqual([null, "41"]);
    expect(observed.detailRequestsAtReconnect).toBe(2);
    await expect
      .poll(() => observed.detailRequests)
      .toBe(observed.detailRequestsAtReconnect + 1);
    await expect(
      page.locator('[data-node-id="verify"]').first(),
    ).toHaveAttribute("title", /verify · success/);
  } finally {
    await dashboard.close();
  }
});

test("the local Queue and Capacity panels show the machine's admission daemon", async ({
  page,
}) => {
  await installMockAPI(page, { queue: wire("queue.json") });
  await page.goto("/queue");
  await expect(page.getByText("daemon v1.2.3, up 1h")).toBeVisible();
  await expect(page.getByText("1 holding, 1 queued")).toBeVisible();
  await expect(page.getByRole("row", { name: "cores 8 4 1 1.50 1.50" })).toBeVisible();
  await expect(page.getByText(/Capacity, In use, and Available come from the budgeted ledger/)).toBeVisible();
  await expect(
    page.getByRole("row", { name: "1 run-plan hello app 3 cores, 2.0 GiB default 48s cores 4s" }),
  ).toBeVisible();

  await page.goto("/capacity");
  await expect(page.getByText("daemon v1.2.3, up 1h")).toBeVisible();
  await expect(page.getByRole("heading", { name: "Host, live" })).toBeVisible();
  await expect(page.getByText("Daemon not running", { exact: false })).toHaveCount(0);
});

test("the capacity panel shows the ledger under a capped machine budget", async ({ page }) => {
  await installMockAPI(page, {
    queue: {
      daemon_version: "v1.2.3",
      ignore_external: true,
      resources: [{
        key: "cores", capacity: 2, held: 1.999, reserved: 2.8,
        external: 8.61, external_source: "unattributed", available: 0.001,
      }],
      holders: [],
      waiters: [],
    },
  });
  await page.goto("/queue");
  await expect(page.getByRole("row", { name: "cores 2 1.999 2.80 8.61 0.001" })).toBeVisible();
  await expect(page.getByText(/Capacity, In use, and Available come from the budgeted ledger/)).toBeVisible();
  await page.goto("/capacity");
  const cores = page.getByRole("row").filter({
    has: page.getByRole("cell", { name: "cores", exact: true }),
  });
  await expect(cores.getByRole("cell").last()).toHaveText("0.001");
  await expect(cores.getByText("8.61", { exact: true })).toBeVisible();
  await expect(page.getByText(/Capacity, Held, and Available come from the budgeted ledger/)).toBeVisible();
  await expect(page.getByText("Admission is configured to ignore external load.")).toBeVisible();
});

test("says plainly when the local admission daemon is not running", async ({
  page,
}) => {
  await installMockAPI(page, {
    queue: { resources: [{ key: "deploy", capacity: 1, held: 1 }] },
  });
  await page.goto("/queue");
  await expect(
    page.getByText("No admission daemon running; nothing is queued."),
  ).toBeVisible();
  await page.goto("/capacity");
  await expect(
    page.getByText("Daemon not running; nothing is being admitted or charged."),
  ).toBeVisible();
});

for (const [path, heading] of [["/queue", "Admission queue"], ["/capacity", "Capacity"]]) {
  test(`${path} reports no daemon only once the queue has answered`, async ({ page }) => {
    const answer = deferred();
    await installMockAPI(page);
    await page.route("**/api/v1/queue", async (route) => {
      await answer.promise;
      await route.fulfill({ json: {} });
    });
    await page.goto(path);
    await page.getByRole("heading", { name: heading, exact: true }).locator("..").locator("span.rounded-full").hover();
    await expect(page.getByText("Reading the admission queue", { exact: true })).toBeVisible();
    answer.resolve();
    await expect(page.getByText("No admission daemon running", { exact: true })).toBeVisible();
  });
}

test("says how to fix an admission daemon that does not answer", async ({ page }) => {
  await installMockAPI(page);
  await page.route("**/api/v1/queue", (route) =>
    route.fulfill({
      status: 503,
      json: { error: { code: "unavailable", message: "The local admission daemon did not answer.", hint: "Stop the sparkwing process 4242 by hand (for example `kill 4242`), then run `sparkwing dashboard open`.", details: { reason: "admission_daemon_silent" } } },
    }),
  );
  const said = "The local admission daemon did not answer. Stop the sparkwing process 4242 by hand (for example `kill 4242`), then run `sparkwing dashboard open`.";
  await page.goto("/queue");
  await expect(page.getByText(said)).toBeVisible();
  await page.goto("/capacity");
  await expect(page.getByText(said)).toBeVisible();
});

test("a signed-in controller without teams hides the machine-local panels", async ({
  page,
}) => {
  const queueReads: string[] = [];
  await page.addInitScript(() => {
    (window as unknown as { __SPARKWING_REQUIRE_LOGIN__: string }).__SPARKWING_REQUIRE_LOGIN__ = "true";
  });
  await installMockAPI(page, {
    queue: wire("queue.json"),
    onRequest: (route) => {
      const path = new URL(route.request().url()).pathname;
      if (path === "/api/v1/queue") queueReads.push(path);
    },
  });
  await page.goto("/queue");
  await expect(page.getByRole("heading", { name: "Queue is local to a machine" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Fleet", exact: true }).first()).toBeVisible();
  await expect(page.getByRole("link", { name: "Queue", exact: true })).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Capacity", exact: true })).toHaveCount(0);
  await page.goto("/capacity");
  await expect(page.getByRole("heading", { name: "Capacity is local to a machine" })).toBeVisible();
  expect(queueReads).toEqual([]);
});

test("surfaces a general controller connection failure", async ({ page }) => {
  await installMockAPI(page, { failPath: "/api/v1/queue" });
  await page.goto("/queue");

  await expect(
    page.getByText("Cannot reach the sparkwing controller", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Admission queue" }),
  ).toBeVisible();
});

test("shows every execution attempt of a job", async ({ page }) => {
  const retriedDetail = {
    ...finishedDetail,
    nodes: finishedDetail.nodes.map((node) => ({
      ...node,
      execution_attempts: [
        {
          attempt: 1,
          executor_kind: "runner",
          executor_name: "design-mac",
          location: "local",
          started_at: "2026-08-27T17:59:00Z",
          finished_at: "2026-08-27T17:59:20Z",
          outcome: "failed",
          failure_reason: "agent_lost",
        },
        {
          attempt: 2,
          executor_kind: "cloud",
          executor_name: "cloud-helper",
          location: "cloud",
          started_at: "2026-08-27T18:00:00Z",
          finished_at: "2026-08-27T18:01:30Z",
          outcome: "success",
        },
      ],
    })),
  };
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: retriedDetail },
  });

  await page.goto(`/runs?run=${finishedRun.id}&node=verify`);

  await expect(
    page.getByRole("region", { name: "Execution history for verify" }),
  ).toBeVisible();
  await expect(page.getByText("Attempt 2", { exact: true })).toBeVisible();
  await expect(page.getByText("Attempt 1", { exact: true })).toBeVisible();
  await expect(page.getByText("runner design-mac")).toBeVisible();
  await expect(page.getByText("failure agent_lost")).toBeVisible();
  await expect(
    page.getByRole("link", {
      name: `Open execution run ${finishedRun.id}`,
      exact: true,
    }).first(),
  ).toHaveAttribute("href", `/runs?run=${finishedRun.id}`);
});

test("keeps run tabs fixed when selecting a node with execution history", async ({ page }) => {
  const detail = {
    ...finishedDetail,
    nodes: finishedDetail.nodes.map((node) => ({
      ...node,
      execution_attempts: [{
        attempt: 1,
        executor_kind: "runner",
        executor_name: "design-mac",
        location: "local",
        started_at: node.started_at,
        finished_at: node.finished_at,
        outcome: "success",
      }],
    })),
  };
  await installMockAPI(page, {
    runs: [finishedRun],
    details: { [finishedRun.id]: detail },
  });
  await page.goto(`/runs?run=${finishedRun.id}`);

  const summaryTab = page.locator('[data-tab-key="summary"]');
  await expect(summaryTab).toBeVisible();
  const before = (await summaryTab.boundingBox())!.y;
  await page.locator('[data-node-id="verify"]').first().click();
  const history = page.getByRole("region", { name: "Execution history for verify" });
  await expect(history).toBeVisible();
  expect((await summaryTab.boundingBox())!.y).toBe(before);
  const attempt = history.getByRole("listitem");
  await expect(attempt).toHaveCount(1);
  expect((await attempt.boundingBox())!.height).toBeLessThanOrEqual(30);
});

test("separates fleet executors, observations, and current activity", async ({
  page,
}) => {
  await installMockAPI(page, {
    runners: [
      {
        name: "design-mac",
        class: "runner",
        location: "local",
        labels: ["arch=arm64", "os=darwin"],
        last_seen: new Date().toISOString(),
        status: "busy",
        active_jobs: [{ run_id: finishedRun.id, job_id: "verify" }],
        max_concurrent: 4,
        headroom: {
          cores: 3,
          memory_bytes: 6 * 1024 ** 3,
          queue_depth: 1,
          observed_at: new Date().toISOString(),
        },
      },
      {
        name: "old-pool",
        class: "cloud",
        location: "",
        labels: [],
        last_seen: new Date().toISOString(),
        status: "idle",
        active_jobs: [],
        max_concurrent: 2,
        headroom: undefined,
      },
    ],
  });

  await page.goto("/cluster");
  await expect(
    page.getByRole("heading", { name: "Fleet", exact: true, level: 1 }),
  ).toBeVisible();

  await page.getByRole("button", { name: /design-mac/ }).click();
  const executor = page.getByRole("region", { name: "Executor" });
  const observed = page.getByRole("region", { name: "Observed liveness" });
  const activity = page.getByRole("region", { name: "Current activity" });
  await expect(executor.getByText("local", { exact: true })).toBeVisible();
  await expect(executor.getByText("os=darwin", { exact: true })).toBeVisible();
  await expect(observed.getByText("3 cores / 6.0 GiB")).toBeVisible();
  await expect(observed.getByText("headroom observed", { exact: true })).toBeVisible();
  await expect(observed.getByText("last observed", { exact: true })).toBeVisible();
  await expect(observed.getByText(/controller accepted this headroom/)).toBeVisible();
  await expect(activity.getByText("4", { exact: true })).toBeVisible();
  await expect(
    activity.getByRole("link", { name: `${finishedRun.id} / verify`, exact: true }),
  ).toHaveAttribute("href", `/runs?run=${finishedRun.id}&node=verify`);

  await page.getByRole("button", { name: /old-pool/ }).click();
  const poolExecutor = page
    .getByRole("button", { name: /old-pool/ })
    .locator("..")
    .getByRole("region", { name: "Executor" });
  await expect(poolExecutor.getByText("None advertised")).toBeVisible();
  await expect(page.getByText("not reported", { exact: true })).toBeVisible();
});

test("keeps every public dashboard navigation target routable", async ({
  page,
}) => {
  await installMockAPI(page);
  const routes = [
    ["Home", "Overview"],
    ["Queue", "Admission queue"],
    ["Crons", "Crons"],
    ["Capacity", "Capacity"],
    ["Fleet", "Fleet"],
    ["Secrets", "Secrets and variables"],
    ["Analytics (preview)", "Analytics"],
  ] as const;
  await page.goto("/");
  await page.getByRole("link", { name: "Runs", exact: true }).click();
  await expect(page).toHaveURL(/\/runs$/);
  await expect(page.getByRole("button", { name: "Activity", exact: true })).toBeVisible();
  for (const [link, heading] of routes) {
    await page.getByRole("link", { name: link, exact: true }).click();
    await expect(
      page.getByRole("heading", { name: heading, exact: true, level: 1 }),
    ).toBeVisible();
  }
  const docs = page.getByRole("link", { name: "Docs", exact: true });
  await expect(docs).toHaveAttribute("href", "https://sparkwing.dev/docs/");
  await expect(docs).toHaveAttribute("target", "_blank");
  await expect(page.getByRole("button", { name: "Log out", exact: true })).toHaveCount(0);
});

test("manages local secrets without an account", async ({ page }) => {
  await installMockAPI(page);
  const stored: Record<string, unknown>[] = [];
  const writes: unknown[] = [];
  await page.route("**/api/v1/secrets", async (route) => {
    if (route.request().method() === "POST") {
      const body = route.request().postDataJSON() as Record<string, unknown>;
      writes.push(body);
      const entry = {
        name: body.name,
        masked: body.masked,
        shared: body.shared,
        value: body.masked ? undefined : body.value,
        principal: "local",
        bound: true,
        created_at: 1,
        updated_at: 1,
      };
      const index = stored.findIndex((row) => row.name === body.name);
      if (index === -1) stored.push(entry);
      else stored[index] = entry;
      await route.fulfill({
        json: {
          secret: entry,
          warning: body.masked && Array.from(String(body.value)).length < 4
            ? "Secret values shorter than 4 characters cannot be masked in logs."
            : undefined,
        },
      });
      return;
    }
    await route.fulfill({ json: { secrets: stored } });
  });
  await page.goto("/secrets");
  await expect(
    page.getByRole("heading", { name: "Secrets and variables", level: 1 }),
  ).toBeVisible();
  await expect(page.getByText(/Use `sparkwing secrets show` on this machine to read a plain variable\./)).toBeVisible();
  const maskingNote = page.getByText(
    /Secret values shorter than 4 characters cannot be masked in logs\./,
  );
  await expect(maskingNote).toHaveCount(0);
  await page.getByLabel("Name", { exact: true }).fill("DEPLOY_KEY");
  await page.getByRole("button", { name: "Save secret" }).click();
  await expect(maskingNote).toHaveText(
    "Saved secret DEPLOY_KEY. Secret values shorter than 4 characters cannot be masked in logs.",
  );
  await page.getByRole("button", { name: "dismiss", exact: true }).click();
  await expect(maskingNote).toHaveCount(0);
  await expect(page.getByText("DEPLOY_KEY", { exact: true })).toBeVisible();
  await expect(page.getByText(/^Every pipeline · updated/)).toBeVisible();

  await page.getByRole("button", { name: "Update", exact: true }).click();
  const replacement = page.getByLabel("New value for DEPLOY_KEY", { exact: true });
  await expect(maskingNote).toHaveCount(0);
  await page.getByRole("button", { name: "Replace value", exact: true }).click();
  await expect(replacement).toHaveCount(0);
  await expect(maskingNote).toHaveText(
    "Updated DEPLOY_KEY. Secret values shorter than 4 characters cannot be masked in logs.",
  );
  await page.getByRole("button", { name: "dismiss", exact: true }).click();
  await page.reload();
  await expect(page.getByRole("button", { name: "Update", exact: true })).toBeVisible();
  await expect(maskingNote).toHaveCount(0);

  await page.getByRole("radio", { name: /^Variable/ }).check();
  await expect(maskingNote).toHaveCount(0);
  await page.getByLabel("Name", { exact: true }).fill("REGION");
  await page.getByLabel("Value", { exact: true }).fill("abc");
  await page.getByRole("button", { name: "Save variable" }).click();
  await expect(page.getByText("abc", { exact: true })).toBeVisible();
  await expect(maskingNote).toHaveCount(0);
  expect(writes).toEqual([
    { name: "DEPLOY_KEY", value: "", masked: true, shared: true },
    { name: "DEPLOY_KEY", value: "", masked: true, shared: true },
    { name: "REGION", value: "abc", masked: false, shared: true },
  ]);
});

test("Overview and Fleet do not request or show service probes", async ({ page }) => {
  const probeRequests: string[] = [];
  page.on("request", (request) => {
    if (request.url().includes("/api/v1/health/services")) {
      probeRequests.push(request.url());
    }
  });
  await installMockAPI(page);
  await page.goto("/");
  await expect(page.getByText("No pending approvals.")).toBeVisible();
  await page.goto("/cluster");
  await expect(page.getByRole("heading", { name: "Fleet", exact: true, level: 1 })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Services", exact: true })).toHaveCount(0);
  expect(probeRequests).toEqual([]);
});

test("an empty Fleet page says what the runner list holds and how to find the cluster pool", async ({ page }) => {
  await installMockAPI(page);
  await page.goto("/cluster");
  await expect(page.getByText("No runner is enrolled or holds work.", { exact: true })).toBeVisible();
  await expect(page.getByText(
    "kubectl get deploy --all-namespaces -l 'app in (sparkwing-runner,sparkwing-launcher)'", { exact: true },
  )).toBeVisible();
  await expect(page.locator('meta[name="description"]')).toHaveAttribute("content", "CI/CD pipelines in Go or TypeScript");
});

test("navigation waits for a chosen tab before fetching other routes", async ({ page }) => {
  await installMockAPI(page);
  const targets = ["/queue", "/crons", "/capacity", "/cluster", "/analytics"];
  const speculative = new Set<string>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.searchParams.has("_rsc")) return;
    for (const target of targets) {
      if (url.pathname === target || url.pathname.startsWith(`${target}/__next`)) {
        speculative.add(target);
      }
    }
  });
  await page.goto("/");
  await page.waitForLoadState("networkidle");
  expect([...speculative]).toEqual([]);

  const crons = page.getByRole("link", { name: "Crons", exact: true });
  await crons.hover();
  await crons.click();
  await expect(page).toHaveURL(/\/crons$/);
  await page.waitForLoadState("networkidle");
  expect([...speculative]).toEqual(["/crons"]);
  const runs = page.getByRole("link", { name: "Runs", exact: true });
  await runs.focus();
  await runs.press("Enter");
  await expect(page).toHaveURL(/\/runs$/);
});


test("promises no analytics section the product does not have", async ({
  page,
}) => {
  await installMockAPI(page);
  await page.goto("/analytics");
  await expect(
    page.getByRole("heading", { name: "Analytics", exact: true, level: 1 }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Trends", exact: true, level: 2 }),
  ).toBeVisible();
  await expect(page.getByText(/Coming soon/i)).toHaveCount(0);
});

test("allocates collision-free ports for parallel static servers", async () => {
  const [first, second] = await Promise.all([
    startStaticDashboard(),
    startStaticDashboard(),
  ]);
  try {
    expect(new URL(first.origin).port).not.toBe(new URL(second.origin).port);
    const responses = await Promise.all([fetch(first.origin), fetch(second.origin)]);
    expect(responses.every((response) => response.ok)).toBe(true);
  } finally {
    await Promise.all([first.close(), second.close()]);
  }
});

test("closes with an active SSE response", async () => {
  let opened: (() => void) | undefined;
  const responseOpened = new Promise<void>((resolve) => {
    opened = resolve;
  });
  const dashboard = await startStaticDashboard((request, response) => {
    if (request.url !== "/never-ending-events") return false;
    response.writeHead(200, {
      "Cache-Control": "no-cache",
      "Content-Type": "text/event-stream",
    });
    response.write("event: heartbeat\ndata: {}\n\n");
    opened?.();
    return true;
  });
  const controller = new AbortController();
  let closePromise: Promise<void> | undefined;
  try {
    const response = await fetch(`${dashboard.origin}/never-ending-events`, {
      signal: controller.signal,
    });
    const bodyFinished = response.text().then(
      () => "completed",
      () => "terminated",
    );
    await responseOpened;

    closePromise = dashboard.close();
    await closePromise;
    expect(await bodyFinished).toBe("terminated");
  } finally {
    controller.abort();
    await (closePromise ?? dashboard.close());
  }
});

test("sends cancel and retry actions for an active run", async ({ page }) => {
  const requests: string[] = [];
  const runningDetail = {
    ...finishedDetail,
    run: runningRun,
    nodes: finishedDetail.nodes.map((node) => ({
      ...node,
      status: "running",
      outcome: "",
      finished_at: undefined,
    })),
  };
  await installMockAPI(page, {
    runs: [runningRun],
    details: { [runningRun.id]: runningDetail },
    onRequest: (route) => {
      if (route.request().method() === "POST") requests.push(route.request().url());
    },
  });
  await page.goto(`/runs?run=${runningRun.id}`);

  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  await page.getByRole("button", { name: "Confirm cancel" }).click();
  await expect
    .poll(() =>
      requests.some((url) => url.endsWith(`/runs/${runningRun.id}/cancel`)),
    )
    .toBe(true);

  await page.getByRole("button", { name: /^Rerun/ }).last().click();
  await page.getByRole("menuitem", { name: /Rerun all/ }).click();
  await expect
    .poll(() =>
      requests.some((url) => url.endsWith(`/runs/${runningRun.id}/retry`)),
    )
    .toBe(true);
});

test("nothing entered for one run acts on the next run selected", async ({ page }) => {
  const other = { ...runningRun, id: "run-20260827-other", pipeline: "other-pipeline" };
  const gate = { ...finishedDetail.nodes[0], id: "gate", status: "approval_pending", outcome: "", finished_at: undefined };
  const started: string[] = [];
  await installMockAPI(page, {
    runs: [runningRun, other],
    details: Object.fromEntries([runningRun, other].map((run) => [run.id, { ...finishedDetail, run, nodes: [gate] }])),
    onRequest: (route) => {
      const request = route.request();
      const pipeline = request.method() === "POST" && /"pipeline":"([^"]*)"/.exec(request.postData() ?? "")?.[1];
      if (pipeline) started.push(pipeline);
    },
  });
  await page.route("**/approvals/gate", (route) =>
    route.fulfill({ json: { run_id: runningRun.id, node_id: "gate", requested_at: "2026-08-27T12:00:00Z" } }),
  );
  await page.goto(`/runs?run=${runningRun.id}`);
  const comment = page.getByPlaceholder("Optional comment").first();
  await comment.fill("ship the first run");
  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(page.getByText("Run Pipeline", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Cancel", exact: true }).first().click();
  await expect(page.getByRole("button", { name: "Confirm cancel" })).toBeVisible();

  await page.locator(`[data-run-id="${other.id}"]`).click();
  await expect(page.getByTestId("run-header")).toContainText(other.pipeline);
  // An armed cancel disarms by itself after four seconds, so look before it can.
  expect.soft(await page.getByRole("button", { name: "Confirm cancel" }).count()).toBe(0);
  await expect.soft(comment).toHaveValue("");
  await page.getByRole("button", { name: "Run", exact: true }).last().click();
  await expect.poll(() => started).toEqual([other.pipeline]);
});

test("says why the controller refused a cancel", async ({ page }) => {
  await installMockAPI(page, {
    runs: [runningRun],
    details: { [runningRun.id]: { run: runningRun, nodes: [] } },
  });
  await page.route(/\/cancel$/, (route) => route.fulfill({
    status: 409, json: { error: { code: "conflict", message: "the run already finished", hint: "Reload the page." } },
  }));
  await page.goto(`/runs?run=${runningRun.id}`);
  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  await page.getByRole("button", { name: "Confirm cancel" }).click();
  await expect(page.getByText(`Could not cancel ${runningRun.id}. Cancelling the run failed (409): the run already finished Reload the page.`)).toBeVisible();
});

for (const status of ["pending", "queued"]) {
  test(`cancels a ${status} run before it starts`, async ({ page }) => {
    const run = {
      ...runningRun,
      status,
      created_at: "2026-10-31T12:00:00Z",
      started_at: "0001-01-01T00:00:00Z",
    };
    const requests: string[] = [];
    await installMockAPI(page, {
      runs: [run],
      details: { [run.id]: { run, nodes: [] } },
      onRequest: (route) => {
        if (route.request().method() === "POST") requests.push(route.request().url());
      },
    });
    await page.goto(`/runs?run=${run.id}`);
    await page.getByRole("button", { name: "Cancel", exact: true }).click();
    await page.getByRole("button", { name: "Confirm cancel" }).click();
    await expect.poll(() => requests.some((url) => url.endsWith(`/runs/${run.id}/cancel`))).toBe(true);
  });
}

test("keeps every run header control inside the phone viewport", async ({ page }) => {
  const run = {
    ...runningRun,
    id: "run-very-long-identifier-0123456789abcdef",
    repo: "organization/long-repository-name",
    pipeline: "a-very-long-pipeline-name-without-spaces",
  };
  await installMockAPI(page, { runs: [run], details: { [run.id]: { run, nodes: [] } } });
  await page.setViewportSize({ width: 375, height: 900 });
  await page.goto(`/runs?run=${run.id}`);
  const rerun = page.getByRole("button", { name: "Rerun", exact: true }).last();
  const runButton = page.getByRole("button", { name: "Run", exact: true });
  // The runs toolbar has its own Rerun, so wait for the detail header's Run.
  await expect(runButton).toBeVisible();
  const header = page.locator("div").filter({ has: rerun }).filter({ has: runButton }).last();
  await expect(header.getByRole("button", { name: "Cancel", exact: true })).toBeVisible();
  const checkControls = async () => {
    const controls = header.locator("button, a, input, select, [role=button]");
    expect(await controls.count()).toBeGreaterThanOrEqual(3);
    for (const control of await controls.all()) {
      await expect(control).toBeVisible();
      const box = await control.boundingBox();
      expect(box, await control.textContent() ?? "control").not.toBeNull();
      expect(box!.x).toBeGreaterThanOrEqual(0);
      expect(box!.x + box!.width).toBeLessThanOrEqual(375);
    }
  };
  await checkControls();
  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  await expect(header.getByRole("button", { name: "Confirm cancel" })).toBeVisible();
  await checkControls();
  await page.getByRole("button", { name: "Confirm cancel" }).click();
  await rerun.click();
  await expect(page.getByRole("menuitem").first()).toBeVisible();
  for (const item of await page.getByRole("menuitem").all()) {
    const box = await item.boundingBox();
    expect(box).not.toBeNull();
    expect(box!.x).toBeGreaterThanOrEqual(0);
    expect(box!.x + box!.width).toBeLessThanOrEqual(375);
  }
});

test("shows queued time instead of a year-one start in every run view", async ({ page }) => {
  const run = {
    ...runningRun,
    id: "run-not-started",
    created_at: "2026-10-31T12:00:00Z",
    started_at: "0001-01-01T00:00:00Z",
    status: "pending",
  };
  await installMockAPI(page, { runs: [run], details: { [run.id]: { run, nodes: [] } } });
  await page.goto("/runs");
  const row = page.locator(`[data-run-id="${run.id}"]`).first();
  await expect(row).toContainText("Not started");
  await expect(row).toContainText("Queued");
  await expect(row).not.toContainText(/\b1,|\d{6,}[mh]/);
  await row.click();
  await expect(page.getByText(/Not started/).first()).toBeVisible();
  for (const name of ["Summary", "Setup"]) {
    await page.getByRole("button", { name, exact: true }).click();
    await expect(page.getByText(/Not started/).first()).toBeVisible();
    await expect(page.locator("body")).not.toContainText(/\b1,|\d{6,}[mh]/);
  }
});

test("renders the crons overview with its health banner", async ({ page }) => {
  await installMockAPI(page, { crons: cronsOverview });
  await page.goto("/crons");

  await expect(
    page.getByRole("heading", { name: "Crons", exact: true, level: 1 }),
  ).toBeVisible();
  const banner = page.getByRole("region", { name: "Cron health" });
  await expect(
    banner.getByText("1 schedule armed on this host", { exact: true }),
  ).toBeVisible();
  await expect(
    banner.getByText("/home/me/.config/systemd/user/sparkwing-crons.timer"),
  ).toBeVisible();

  await expect(page.locator("[data-schedule-id]")).toHaveCount(2);
  await expect(
    page.locator(`[data-schedule-id="${armedCron.id}"]`).getByText(/^in \d+h/),
  ).toBeVisible();

  const toggle = page.getByRole("button", { name: /show undeclared \(1\)/ });
  await expect(toggle).toBeVisible();
  await toggle.click();
  await expect(page.locator("[data-schedule-id]")).toHaveCount(3);
});

test("warns when the cron tick has gone stale", async ({ page }) => {
  await installMockAPI(page, {
    crons: {
      health: { ...healthyCronHealth, tick_stale: true },
      schedules: [armedCron],
    },
  });
  await page.goto("/crons");

  const banner = page.getByRole("region", { name: "Cron health" });
  await expect(banner.getByText(/Cron ticks have stopped/)).toBeVisible();
  await expect(banner.getByText(/sparkwing schedules install/)).toBeVisible();
});

test("names what a locked schedule runs and warns when the checkout has moved past it", async ({
  page,
}) => {
  await installMockAPI(page, {
    crons: {
      health: {
        ...healthyCronHealth,
        armed: 1,
        paused: 0,
        undeclared: 0,
        schedules: 1,
        locked: 1,
        following: 0,
        ahead: 1,
        remedy:
          "1 schedule(s) are pinned behind the checkout; re-run `sparkwing schedules install` to pin the checkout as it stands",
      },
      schedules: [aheadCron],
    },
  });
  await page.goto("/crons");

  const row = page.locator(`[data-schedule-id="${aheadCron.id}"]`);
  await expect(row.getByText("ahead", { exact: true })).toBeVisible();
  await expect(row.getByText("abc1234", { exact: true })).toBeVisible();

  const banner = page.getByRole("region", { name: "Cron health" });
  await expect(banner.getByText(/moved past a pin/)).toBeVisible();
  await expect(banner.getByText(/pin the checkout as it stands/)).toBeVisible();
});

test("marks an overridden schedule and shows the declaration beside it", async ({
  page,
}) => {
  await installMockAPI(page, {
    crons: {
      health: {
        ...healthyCronHealth,
        armed: 1,
        paused: 0,
        undeclared: 0,
        schedules: 1,
        stale_override: 1,
      },
      schedules: [overriddenCron],
    },
    cronDetail: {
      schedule: overriddenCron,
      fires: [
        {
          ...fireTemplate,
          id: "crf_11",
          schedule_id: overriddenCron.id,
          due_at: isoFromNow(-19 * 3_600_000),
          decided_at: isoFromNow(-19 * 3_600_000 + 700),
          outcome: "fired",
          run_id: "run_ovr",
          detail: "",
          args: { depth: "deep", "dry-run": "true" },
          run_status: "success",
        },
      ],
      upcoming: [isoFromNow(6 * 3_600_000)],
    },
  });
  await page.goto(`/crons?schedule=${overriddenCron.id}`);

  const row = page.locator(`[data-schedule-id="${overriddenCron.id}"]`);
  await expect(row.getByText("override", { exact: true })).toBeVisible();
  await expect(row.getByText("0 5 * * *", { exact: true })).toBeVisible();

  const pane = page.getByRole("region", { name: "Schedule detail" });
  const cron = pane.locator('[data-cadence-field="cron"]');
  await expect(cron.getByText("0 3 * * *", { exact: true })).toBeVisible();
  await expect(cron.getByText("0 5 * * *", { exact: true })).toBeVisible();
  await expect(
    pane.locator('[data-cadence-field="tz"]').getByText("America/Denver", {
      exact: true,
    }),
  ).toBeVisible();
  await expect(pane.getByText(/still applies/)).toBeVisible();
  await expect(
    pane.getByText("--depth=deep --dry-run=true", { exact: true }),
  ).toBeVisible();

  const banner = page.getByRole("region", { name: "Cron health" });
  await expect(banner.getByText(/dotfiles\/vault-sweep/)).toBeVisible();
  await expect(
    banner.getByText(/declaration that has changed/),
  ).toBeVisible();
});

test("pauses a schedule and flips the row it acted on", async ({ page }) => {
  const posted: string[] = [];
  let paused = false;
  await installMockAPI(page, {
    crons: () => ({
      health: healthyCronHealth,
      schedules: [
        paused ? { ...armedCron, paused: true, state: "paused" } : armedCron,
      ],
    }),
    onCronAction: (id, action) => {
      posted.push(`${id}/${action}`);
      if (action === "pause") paused = true;
    },
  });
  await page.goto("/crons");

  const row = page.locator(`[data-schedule-id="${armedCron.id}"]`);
  await row.getByRole("button", { name: "Pause", exact: true }).click();
  await expect.poll(() => posted).toContain(`${armedCron.id}/pause`);
  await expect(
    row.getByRole("button", { name: "Resume", exact: true }),
  ).toBeVisible();
  await expect(row.getByText("paused", { exact: true })).toBeVisible();
});

test("deep-links a schedule and links its fires back to runs", async ({
  page,
}) => {
  await installMockAPI(page, { crons: cronsOverview, cronDetail });
  await page.goto(`/crons?schedule=${armedCron.id}`);

  const pane = page.getByRole("region", { name: "Schedule detail" });
  await expect(pane.getByText(armedCron.name, { exact: true })).toBeVisible();
  await expect(pane.getByText("skip if running", { exact: true })).toBeVisible();
  await expect(pane.getByText("1h", { exact: true })).toBeVisible();
  await expect(
    pane.getByText("previous run still holding admission"),
  ).toBeVisible();
  await expect(pane.getByText("success", { exact: true })).toBeVisible();
  await expect(
    pane.getByRole("link", { name: "run_abc", exact: true }).first(),
  ).toHaveAttribute("href", "/runs?run=run_abc");
});

test("explains how to declare a schedule when the host has none", async ({
  page,
}) => {
  await installMockAPI(page);
  await page.goto("/crons");

  await expect(
    page.getByRole("heading", { name: "Crons", exact: true, level: 1 }),
  ).toBeVisible();
  await expect(
    page.getByText("No schedules are armed on this host.", { exact: true }),
  ).toBeVisible();
  await expect(page.getByText("on: schedule:", { exact: true })).toBeVisible();
  await expect(
    page.getByText("sparkwing schedules install", { exact: true }),
  ).toBeVisible();
  await expect(page.locator("[data-schedule-id]")).toHaveCount(0);
});


test("cron history shows run results, hover details and run links", async ({ page }) => {
  const fires = [
    { ...cronDetail.fires[0], id: "newest", run_status: "success" },
    { ...cronDetail.fires[0], id: "failure", due_at: isoFromNow(-12 * 3_600_000), run_id: "failed_run", run_status: "failed" },
    cronDetail.fires[1],
  ];
  await installMockAPI(page, { crons: { ...cronsOverview, schedules: [armedCron] }, cronDetail: { ...cronDetail, fires } });
  await page.goto("/crons");
  const bars = page.locator("[data-fire-id]");
  await expect(bars).toHaveCount(3);
  await expect(bars.nth(0)).toHaveAttribute("data-fire-id", "crf_01");
  await expect(bars.nth(1)).toHaveClass(/bg-red-400/);
  await expect(bars.nth(2)).toHaveClass(/bg-green-400/);
  await bars.nth(1).focus();
  await expect(page.getByText("Status: failed", { exact: true })).toBeVisible();
  await bars.nth(1).blur();
  await bars.nth(1).hover();
  await expect(page.getByText("Status: failed", { exact: true })).toBeVisible();
  await expect(page.getByText("Outcome: fired", { exact: true })).toBeVisible();
  await bars.nth(0).click();
  await expect(page.getByRole("region", { name: "Schedule detail" })).toBeVisible();
  await bars.nth(1).click();
  await expect(page).toHaveURL(/\/runs\?run=failed_run$/);
});

test("cron history distinguishes empty and unavailable history", async ({ page }) => {
  await installMockAPI(page, { crons: { ...cronsOverview, schedules: [armedCron] }, cronDetail: { ...cronDetail, fires: [] } });
  await page.goto("/crons");
  await expect(page.getByText("No fires yet", { exact: true })).toBeVisible();
  await page.route("**/api/v1/schedules/*", route => route.fulfill({ status: 503, body: "unavailable" }));
  await page.reload();
  await expect(page.getByText("History unavailable", { exact: true })).toBeVisible();
});


test("cron detail stays on screen when a refresh fails and drops for another schedule", async ({ page }) => {
  let failing = false;
  await installMockAPI(page, { crons: cronsOverview, cronDetail });
  await page.route("**/api/v1/schedules/*", (route) =>
    failing ? route.fulfill({ status: 503, body: "unavailable" }) : route.fallback());
  await page.clock.install();
  await page.goto(`/crons?schedule=${armedCron.id}`);
  const pane = page.getByRole("region", { name: "Schedule detail" });
  const name = pane.getByRole("heading", { name: armedCron.name, exact: true });
  await expect(name).toBeVisible();
  await expect(pane.getByRole("alert")).toHaveCount(0);

  failing = true;
  await page.clock.runFor(5_000);
  await expect(pane.getByRole("alert")).toContainText("could not complete this request");
  await expect(name).toBeVisible();
  await expect(pane.getByText("previous run still holding admission")).toBeVisible();

  failing = false;
  await page.clock.runFor(5_000);
  await expect(pane.getByRole("alert")).toHaveCount(0);
  await expect(name).toBeVisible();

  failing = true;
  await page.locator(`[data-schedule-id="${pausedCron.id}"]`).getByText(pausedCron.name).click();
  await expect(pane.getByRole("alert")).toBeVisible();
  await expect(name).toHaveCount(0);
});

test("cron detail deep links survive hidden and missing schedules", async ({ page }) => {
  await installMockAPI(page, { crons: cronsOverview, cronDetail: { ...cronDetail, schedule: undeclaredCron } });
  await page.goto(`/crons?schedule=${undeclaredCron.id}`);
  await expect(page.getByRole("region", { name: "Schedule detail" }).getByRole("heading", { name: undeclaredCron.name, exact: true })).toBeVisible();
  await page.route("**/api/v1/schedules/missing", route => route.fulfill({ status: 404 }));
  await page.goto("/crons?schedule=missing");
  await expect(page.getByText("That schedule is not on this host.")).toBeVisible();
});


test("a page link keeps its own filters over the session's saved ones", async ({ page }) => {
  const lists: URL[] = [];
  await installMockAPI(page, {
    runs: [finishedRun],
    onRequest: (route) => {
      const url = new URL(route.request().url());
      if (url.pathname === "/api/v1/runs") lists.push(url);
    },
  });
  await page.addInitScript(() => sessionStorage.setItem("sparkwing.runFilters", "status=failed"));
  await page.goto("/runs?older=1791478850000000000:run-older");
  await expect.poll(() => lists.length).toBeGreaterThan(0);
  await expect(page.locator(`[data-run-id="${finishedRun.id}"]`)).toBeVisible();
  expect(new URL(page.url()).searchParams.has("status")).toBe(false);
  expect(lists.every((url) => !url.searchParams.has("status"))).toBe(true);
  expect(lists.at(-1)?.searchParams.get("after_id")).toBe("run-older");

  await page.goto("/runs");
  await expect(page).toHaveURL(/(?:\?|&)status=failed(?:&|$)/);
});

test("runs trigger filters persist and offer badge include and exclude", async ({ page }) => {
  const scheduled = { ...runningRun, trigger_source: "schedule" };
  await installMockAPI(page, { runs: [finishedRun, scheduled] });
  // The controller applies run filters, so this stand-in answers the trigger filters it is sent.
  await page.route("**/api/v1/runs?**", async (route) => {
    const params = new URL(route.request().url()).searchParams;
    const include = params.get("trigger_source")?.split(",");
    const exclude = params.get("exclude_trigger_source")?.split(",") ?? [];
    const runs = [finishedRun, scheduled].filter(
      (r) =>
        (!include || include.includes(r.trigger_source ?? "")) &&
        !exclude.includes(r.trigger_source ?? ""),
    );
    await route.fulfill({ json: { runs } });
  });
  await page.goto("/runs");
  const githubRow = page.locator(`[data-run-id="${finishedRun.id}"]`);
  const scheduledRow = page.locator(`[data-run-id="${scheduled.id}"]`);
  await expect(page.getByRole("button", { name: /^TRIGGER/ })).toBeVisible();
  await githubRow.getByText("github", { exact: true }).click();
  await page.getByRole("button", { name: "+ filter to github", exact: true }).click();
  await expect(page).toHaveURL(/(?:\?|&)trigger=github(?:&|$)/);
  await expect(scheduledRow).toHaveCount(0);
  await page.reload();
  await expect(githubRow).toBeVisible();
  await expect(scheduledRow).toHaveCount(0);
  await githubRow.getByText("github", { exact: true }).click();
  await page.getByRole("button", { name: /exclude github/, exact: false }).click();
  await expect(page).toHaveURL(/(?:\?|&)ntrigger=github(?:&|$)/);
  await expect(githubRow).toHaveCount(0);
  await expect(scheduledRow).toBeVisible();
  await page.goto("/runs?view=pipelines&trigger=schedule");
  await expect(page.getByRole("heading", { name: "Pipelines", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: /pre-commit/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /deploy-production/ })).toHaveCount(0);
});

for (const count of [999, 1000]) {
  test(`overview marks capped history at ${count} runs`, async ({ page }) => {
    await installMockAPI(page, {
      runs: Array.from({ length: count }, (_, index) => ({
        ...finishedRun,
        id: `run-${index}`,
        started_at: isoFromNow(-86_400_000),
        finished_at: isoFromNow(-86_340_000),
      })),
    });
    await page.goto("/");
    await expect(page.getByText("Loading...")).toHaveCount(0);
    const notice = page.getByText(
      "Metrics use the latest 1000 runs and may exclude older history.",
    );
    if (count === 1000) {
      await expect(notice).toBeVisible();
    } else {
      await expect(notice).toHaveCount(0);
    }
  });
}

test("Search finds an older run through server-side filters", async ({ page }) => {
  const older = {
    ...finishedRun,
    id: "older-match",
    pipeline: "build",
    git_branch: "rare",
    git_sha: "deadbeef1234",
  };
  const newer = Array.from({ length: 201 }, (_, index) => ({
    ...finishedRun,
    id: `newer-${index}`,
    pipeline: "build",
    git_branch: "main",
    git_sha: "cafebabe1234",
  }));
  const searched: URL[] = [];
  const runLists: URL[] = [];
  await installMockAPI(page, {
    runs: newer,
    onRequest: (route) => {
      const url = new URL(route.request().url());
      if (url.pathname === "/api/v1/runs") runLists.push(url);
    },
  });
  await page.route("**/api/v1/runs/grep?**", async (route) => {
    searched.push(new URL(route.request().url()));
    await route.fulfill({
      json: {
        query: "needle",
        matches: [{ run_id: older.id, pipeline: older.pipeline, node_id: "build", line: 1, content: "needle in old archive" }],
        runs: { [older.id]: older },
        total: 1,
        runs_scanned: 1,
        runs_matching: 1,
      },
    });
  });

  await page.goto("/runs?view=search&pipeline=build&status=success&branch=rare&commit=deadbee&gsince=all&gq=needle");
  await expect(page.getByText("needle in old archive")).toBeVisible();
  expect(searched).toHaveLength(1);
  expect(searched[0].searchParams.getAll("pipeline")).toEqual(["build"]);
  expect(searched[0].searchParams.getAll("status")).toEqual(["success"]);
  expect(searched[0].searchParams.getAll("branch")).toEqual(["rare"]);
  expect(searched[0].searchParams.getAll("sha")).toEqual(["deadbee"]);
  expect(searched[0].searchParams.has("since")).toBe(false);
  expect(searched[0].searchParams.getAll("run_id")).toEqual([]);
  expect(runLists).toHaveLength(0);
  await expect(page.getByRole("button", { name: /^TRIGGER/ })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^REPO/ })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^TAG/ })).toHaveCount(0);
});

test("both log searches say what they left out", async ({ page }) => {
  await installMockAPI(page, { runs: [finishedRun], details: { [finishedRun.id]: finishedDetail } });
  const match = (line: number) => ({ run_id: "run-a", pipeline: "build", node_id: "build", line, content: `needle ${line}` });
  const older = { after_id: "run-a", after_started_at: "1791478850123456789" };
  await page.route("**/api/v1/runs/grep?**", (route) => route.fulfill({ json: route.request().url().includes("after_id")
    ? { query: "needle", matches: [], runs: {}, total: 0, runs_scanned: 1, runs_matching: 1, skipped_logs: 1 }
    : { query: "needle", matches: [match(1), match(2)], runs: { "run-a": { ...finishedRun, id: "run-a" } }, total: 12, runs_scanned: 1, runs_matching: 2, skipped_logs: 1, next_cursor: older } }));
  await page.goto("/runs?view=search&gq=needle&gsince=all");
  await expect(page.getByText("2 matches across 1 run (the first 10 of each job; 12 in all)")).toBeVisible();
  await expect(page.getByText("1 job log could not be searched in full, so matches may be missing.")).toBeVisible();
  await page.getByRole("button", { name: "Search older runs" }).click();
  await expect(page.getByText("2 job logs could not be searched in full, so matches may be missing.")).toBeVisible();

  let skipped = 1;
  await page.route("**/logs/search?**", (route) => route.fulfill({ json: { query: "needle", results: [], total: 0, skipped_logs: skipped } }));
  await page.goto(`/runs?run=${finishedRun.id}`);
  await page.getByRole("button", { name: "Logs", exact: true }).click();
  await page.getByPlaceholder("find in run").fill("needle");
  await expect(page.getByTitle("1 job log could not be searched in full, so matches may be missing.")).toHaveText("partial");
  skipped = 0;
  await page.getByPlaceholder("find in run").fill("needles");
  await expect(page.getByText("partial", { exact: true })).toHaveCount(0);
});

test("a failed search for older runs keeps the matches found and can be retried", async ({ page }) => {
  await installMockAPI(page);
  const searched: URL[] = [];
  const cursor = { after_id: "run-a", after_started_at: "1791478850123456789" };
  await page.route("**/api/v1/runs/grep?**", async (route) => {
    const url = new URL(route.request().url());
    searched.push(url);
    if (!url.searchParams.has("after_id")) {
      await route.fulfill({
        json: {
          query: "needle",
          matches: [{ run_id: "run-a", pipeline: "build", node_id: "build", line: 1, content: "needle on the first page" }],
          runs: { "run-a": { ...finishedRun, id: "run-a" } },
          total: 1,
          runs_scanned: 200,
          runs_matching: 200,
          next_cursor: cursor,
        },
      });
    } else if (searched.length === 2) {
      await route.fulfill({ status: 503, body: "busy" });
    } else {
      await route.fulfill({
        json: {
          query: "needle",
          matches: [{ run_id: "run-b", pipeline: "build", node_id: "build", line: 2, content: "needle on the second page" }],
          runs: { "run-b": { ...finishedRun, id: "run-b" } },
          total: 1,
          runs_scanned: 30,
          runs_matching: 30,
        },
      });
    }
  });
  await page.goto("/runs?view=search&gq=needle&gsince=all");
  await expect(page.getByText("needle on the first page")).toBeVisible();
  const older = page.getByRole("button", { name: "Search older runs" });
  await older.click();
  await expect(page.getByText(/^error: Sparkwing could not complete this request/)).toBeVisible();
  await expect(page.getByText("needle on the first page")).toBeVisible();
  await older.click();
  await expect(page.getByText("needle on the second page")).toBeVisible();
  await expect(page.getByText("needle on the first page")).toBeVisible();
  await expect(page.getByText(/searched 230 runs, every matching run/)).toBeVisible();
  expect(searched[1].searchParams.get("after_started_at")).toBe(cursor.after_started_at);
  expect(searched[2].searchParams.get("after_id")).toBe("run-a");
});

test("Search keeps visible filters aligned with same-view navigation", async ({ page }) => {
  const searched: URL[] = [];
  await installMockAPI(page);
  await page.route("**/api/v1/runs/grep?**", async (route) => {
    searched.push(new URL(route.request().url()));
    await route.fulfill({
      json: { query: "needle", matches: [], runs: {}, total: 0, runs_scanned: 0, runs_matching: 0 },
    });
  });
  await page.goto("/runs?view=search&gq=needle&pipeline=build&commit=deadbee");
  await expect.poll(() => searched.length).toBe(1);
  await expect(page.getByLabel("Pipeline")).toHaveValue("build");

  await page.evaluate(() => {
    history.pushState(null, "", "/runs?view=search&gq=needle&pipeline=deploy&branch=release&commit=cafebabe");
  });
  await expect(page.getByLabel("Pipeline")).toHaveValue("deploy");
  await expect(page.getByLabel("Branch")).toHaveValue("release");
  await expect(page.getByLabel("Commit")).toHaveValue("cafebabe");
  await page.getByRole("button", { name: "search", exact: true }).click();
  await expect.poll(() => searched.length).toBeGreaterThanOrEqual(2);
  const submitted = searched.at(-1)!;
  expect(submitted.searchParams.getAll("pipeline")).toEqual(["deploy"]);
  expect(submitted.searchParams.getAll("branch")).toEqual(["release"]);
  expect(submitted.searchParams.getAll("sha")).toEqual(["cafebabe"]);

  const beforeInvalid = searched.length;
  await page.getByLabel("Commit").fill(", ,");
  await page.getByRole("button", { name: "search", exact: true }).click();
  await expect(page.getByText("Commit must be a hexadecimal SHA prefix.")).toBeVisible();
  expect(searched).toHaveLength(beforeInvalid);
});

test("runs list rows lead with status and stay put while the columns collapse", async ({ page }) => {
  await page.setViewportSize({ width: 1300, height: 800 });
  await page.emulateMedia({ reducedMotion: "reduce" });
  const assertedRun = { ...finishedRun, trust_class: "asserted" };
  await installMockAPI(page, {
    runs: [assertedRun, { ...runningRun, trust_class: "asserted" }],
    details: { [finishedRun.id]: { ...finishedDetail, run: assertedRun } },
  });
  await page.goto("/runs");
  const rows = page.locator("[data-run-id]");
  await expect(rows).toHaveCount(2);
  await expect(rows.filter({ hasText: "Trust:" })).toHaveCount(0);
  const firstItemTop = () =>
    page.evaluate(() => {
      const column = document.querySelector("#runs-column")!;
      const item = column.querySelector("[data-run-id], [data-rail-id]")!;
      return item.getBoundingClientRect().top;
    });
  const top = await firstItemTop();

  await rows.first().click();
  await expect(page).toHaveURL(/run=run-20260827-001/);
  await expect(rows.filter({ hasText: "Trust:" })).toHaveCount(0);
  expect(await firstItemTop()).toBe(top);

  await page.getByRole("button", { name: "Collapse Runs" }).click();
  await expect(page.getByLabel("Runs rail")).toBeVisible();
  expect(await firstItemTop()).toBe(top);
  await page.getByRole("button", { name: "Collapse Nodes" }).click();
  await expect(page.getByLabel("Nodes rail")).toBeVisible();
  expect(await firstItemTop()).toBe(top);
  await page.getByRole("button", { name: "Expand Runs and Nodes" }).hover();
  await expect(page.getByRole("tooltip")).toBeVisible();
  expect(await firstItemTop()).toBe(top);
  await page.getByRole("button", { name: "Expand Runs and Nodes" }).click();
  await expect(page.getByLabel("Runs rail")).toHaveCount(0);
  expect(await firstItemTop()).toBe(top);
  await expect(rows.first()).toHaveClass(/ring-violet-300/);
  expect(await firstItemTop()).toBe(top);

  await page.locator('[data-tab-key="setup"]').click();
  await expect(page.getByText("asserted", { exact: true })).toBeVisible();
});

test("Start a run keeps keyboard focus inside the dialog and returns it on close", async ({ page }) => {
  await installMockAPI(page, { runs: [finishedRun] });
  await page.goto("/runs");
  const opener = page.getByRole("button", { name: "+ Start a run" });
  await opener.click();
  const dialog = page.getByRole("dialog", { name: "Start a run" });
  await expect(dialog).toBeVisible();
  const focusInDialog = () =>
    dialog.evaluate((element) => element.contains(document.activeElement));
  await expect.poll(focusInDialog).toBe(true);
  const stops = await dialog.evaluate(
    (element) => element.querySelectorAll("button, input, a[href]").length,
  );
  for (const key of ["Tab", "Shift+Tab"]) {
    for (let i = 0; i <= stops + 1; i++) {
      await page.keyboard.press(key);
      expect(await focusInDialog()).toBe(true);
    }
  }
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(opener).toBeFocused();
});

test("Help stays inside a narrow viewport", async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 800 });
  await installMockAPI(page, { runs: [finishedRun] });
  await page.goto("/runs");
  await page.getByRole("button", { name: "Help", exact: true }).focus();
  await page.keyboard.press("Enter");
  const panel = page.getByRole("dialog", { name: "Help" });
  await expect(panel).toBeVisible();
  const box = await panel.boundingBox();
  expect(box).not.toBeNull();
  expect(box!.x).toBeGreaterThanOrEqual(0);
  expect(box!.x + box!.width).toBeLessThanOrEqual(360);
});

test("a dependent cancelled before it started explains why in its logs", async ({ page }) => {
  const failedRun = { ...finishedRun, status: "failed" };
  const detail = {
    run: failedRun,
    nodes: [
      { ...finishedDetail.nodes[0], id: "build", status: "failed", outcome: "failed", error: "exit status 1", work: undefined },
      {
        id: "deploy",
        status: "cancelled",
        outcome: "cancelled",
        deps: ["build"],
        attempt: 0,
        status_detail: 'upstream_failed: blocked by "build" (failed); fix the dependency and retry the run',
        finished_at: "2026-08-27T18:01:30Z",
        duration_ms: 0,
      },
    ],
  };
  await installMockAPI(page, { runs: [failedRun], details: { [failedRun.id]: detail } });
  await page.route(/\/api\/v1\/runs\/[^/]+\/jobs\/deploy\/logs(\?|$)/, (route) =>
    route.fulfill({ contentType: "application/x-ndjson", body: "" }),
  );
  await page.goto(`/runs?run=${failedRun.id}&node=deploy`);
  await page.getByRole("button", { name: "Logs", exact: true }).click();
  await expect(page.getByText("No logs captured for this node.")).toBeVisible();
  await expect(page.getByText(detail.nodes[1].status_detail as string, { exact: true })).toBeVisible();
});
