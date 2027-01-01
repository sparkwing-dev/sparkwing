import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import type { Context } from "../index.d.ts";
import { ConcurrencyGroup, Generated, Plan, dir, goModules, npm, refTo, refToLastRun, startup } from "../src/plan.ts";
import { SDKError } from "../src/errors.ts";

test("flat declarations keep zero and false settings and leave authority to the host", () => {
  const plan = new Plan()
    .priority(0)
    .claimWait(0)
    .admissionClass("default")
    .checkout({ depth: 0, fullHistory: false, tags: false, submodules: false, lfs: false });
  const gate = plan.approval("gate", { timeoutMs: 0, onTimeout: "deny" }).skipIf(() => false, { budgetMs: 0 });
  const build = plan
    .job("build", () => 1)
    .needs(gate)
    .retry(0, { backoffMs: 0 })
    .timeout(0)
    .noProgressTimeout(0)
    .cores(0.25)
    .memoryGB(1.5)
    .memo(() => "key", { ttlMs: 0 })
    .env("CI", "1")
    .env("NODE_OPTIONS", "--stack-trace-limit=50", startup());
  build.cache(goModules(), npm(), dir("./web/node_modules/", "web/package-lock.json"));
  const capacity = new ConcurrencyGroup("builds", { scope: "box", capacity: 2, queueTimeoutMs: 0 });
  plan.concurrency(capacity);
  build.concurrency(capacity, 2);
  const doc = plan.toDoc();
  assert.deepEqual(Object.keys(doc).sort(), ["admission_class", "claim_wait_ms", "concurrency", "jobs", "priority", "source"]);
  assert.deepEqual(doc.source, { depth: 0, full_history: false, tags: false, submodules: false, lfs: false });
  assert.deepEqual(doc.concurrency, [{ group: "builds", scope: "box", capacity: 2, queue_timeout_ms: 0 }]);
  assert.deepEqual(doc.jobs[0], {
    id: "gate",
    approval: { timeout_ms: 0, on_timeout: "deny" },
    skip_if_budget_ms: 0,
    closures: { skip_if: ["gate/skip_if/0"] },
  });
  const job = doc.jobs[1]!;
  assert.deepEqual(job.retry, { attempts: 0, backoff_ms: 0 });
  assert.equal(job.timeout_ms, 0);
  assert.equal(job.no_progress_timeout_ms, 0);
  assert.equal(job.cores, 0.25);
  assert.equal(job.memory_bytes, 1610612736);
  plan.job("tiny",()=>1).cores(0.1);
  assert.equal(plan.toDoc().jobs.find(job=>job.id==="tiny")?.cores,0.1);
  assert.deepEqual(job.memo, { ttl_ms: 0 });
  assert.deepEqual(job.env, { CI: { value: "1" }, NODE_OPTIONS: { value: "--stack-trace-limit=50", startup: true } });
  assert.deepEqual(job.caches, [
    { name: "go-modules", resolver: "go-modules", key_files: ["go.sum"] },
    { name: "npm", resolver: "npm", key_files: ["package-lock.json"] },
    { name: "node_modules", path: "./web/node_modules/", key_scope: "web/node_modules", key_files: ["web/package-lock.json"] },
  ]);
  assert.deepEqual(job.steps, [{ id: "run" }]);
  assert.equal(job.result_step, "run");
});

test("groups expand dependencies and modify their own members", () => {
  const plan = new Plan();
  const a = plan.job("a", () => 1);
  const b = plan.job("b", () => 2);
  const group = plan.groupJobs("checks", a, b).retry(2).optional().needsTools("git", "git").requires("os=linux");
  const consumer = plan.job("consumer").needs(group).needsIfPresent("omitted").consumes(group, { into: "out" });
  const s1 = consumer.step("one", () => 1);
  const s2 = consumer.step("two", () => 2);
  const steps = consumer.groupSteps("pair", s1, s2).skipIf(() => false);
  consumer
    .step("end", () => 3)
    .needs(steps)
    .result()
    .risk("prod")
    .optional()
    .finally()
    .safeWithoutDryRun();
  consumer.failurePolicy("collect_all");
  const doc = plan.toDoc();
  assert.deepEqual(doc.jobs[0]?.requires, ["os=linux", "tool:git"]);
  assert.deepEqual(doc.jobs[1]?.groups, ["checks"]);
  assert.equal(doc.jobs[0]?.optional, true);
  assert.equal(doc.jobs[0]?.continue_on_error, true);
  assert.deepEqual(doc.jobs[2]?.deps, ["a", "b"]);
  assert.deepEqual(doc.jobs[2]?.deps_if_present, ["omitted"]);
  assert.deepEqual(doc.jobs[2]?.consumes, [
    { producer: "a", into: "out" },
    { producer: "b", into: "out" },
  ]);
  assert.deepEqual(doc.jobs[2]?.steps?.[0]?.groups, ["pair"]);
  assert.deepEqual(doc.jobs[2]?.steps?.[2], {
    id: "end",
    needs: ["one", "two"],
    risks: ["prod"],
    optional: true,
    continue_on_error: true,
    finally: true,
    safe_without_dry_run: true,
  });
});

test("closures locate the declared bodies, hooks and typed recovery jobs", async () => {
  const plan = new Plan();
  const events: string[] = [];
  const job = plan
    .job("work")
    .skipIf(() => false)
    .beforeRun(() => {
      events.push("before");
    })
    .verify(() => {
      events.push("verify");
    })
    .afterRun((_ctx, result) => {
      events.push(result.outcome);
    })
    .memo(() => "memo");
  const step = job
    .step("s", () => 1)
    .dryRun(() => 2)
    .result()
    .skipIf(() => true);
  const recovery = job.onFailure("recover", () => 3).retry(1);
  const approvalRecovery = plan.approval("approve").onFailure("approve-recover", () => 4);
  assert.equal(recovery.id, "recover");
  assert.equal(approvalRecovery.id, "approve-recover");
  const doc = plan.toDoc();
  assert.equal(doc.jobs.find((j) => j.id === "recover")?.on_failure_of, "work");
  assert.deepEqual(
    job
      .closures()
      .map((c) => c.kind)
      .sort(),
    ["after_run", "before_run", "memo_key", "skip_if", "skip_if", "verify"],
  );
  assert.equal(plan.findClosure("work/step/s/skip_if/0")?.step, step);
  assert.equal(plan.findJob("work")?.findStep("s"), step);
  const ctx = {} as Context;
  assert.equal(await step.body(ctx), 1);
  assert.equal(await step.dryRunBody?.(ctx), 2);
  for (const closure of job.closures()) {
    if (closure.kind === "before_run" || closure.kind === "verify") await closure.fn(ctx);
    if (closure.kind === "after_run") await closure.fn(ctx, { outcome: "failed" });
  }
  assert.deepEqual(events, ["before", "verify", "failed"]);
});

test("generators label expansions and insert replay code atomically", async () => {
  const plan = new Plan();
  const source = plan.job("source", () => ({ values: [1, 2] }));
  const generator = source.generate((generated, output) => {
    for (const n of output.values) generated.job(`item-${n}`, () => n);
  });
  plan.job("join", () => undefined).needsGenerated(generator);
  const closure = plan.findClosure(generator.id);
  assert.equal(closure?.kind, "generate");
  if (closure?.kind !== "generate") throw new Error("missing generator closure");
  const generated = new Generated(source, generator.id, plan);
  await closure.fn(generated, { values: [3] }, {} as Context);
  assert.deepEqual(generated.toDoc().jobs, [
    { id: "item-3", deps: ["source"], groups: [generator.id], steps: [{ id: "run" }], result_step: "run" },
  ]);
  plan.insert(generated);
  assert.equal(
    await plan
      .findJob("item-3")
      ?.findStep("run")
      ?.body({} as Context),
    3,
  );

});

test("jobFanOut declares one job per item and groups them for dependents and modifiers", async () => {
  const plan = new Plan();
  const seen: [string, number][] = [];
  const cells = plan
    .jobFanOut("test", ["22", "24"], (version, index) => {
      seen.push([version, index]);
      return [`test-node${version}`, () => version];
    })
    .retry(2)
    .cache(npm());
  plan.job("build", () => undefined).needs(cells);
  assert.deepEqual(seen, [
    ["22", 0],
    ["24", 1],
  ]);
  assert.deepEqual(
    cells.members.map((job) => job.id),
    ["test-node22", "test-node24"],
  );
  const doc = plan.toDoc();
  for (const id of ["test-node22", "test-node24"]) {
    const spec = doc.jobs.find((job) => job.id === id);
    assert.deepEqual(spec?.groups, ["test"]);
    assert.equal(spec?.retry?.attempts, 2);
    assert.deepEqual(spec?.caches?.map((cache) => cache.name), ["npm"]);
  }
  assert.deepEqual(doc.jobs.find((job) => job.id === "build")?.deps, ["test-node22", "test-node24"]);
  assert.equal(await plan.findJob("test-node24")?.findStep("run")?.body({} as Context), "24");
  assert.throws(() => plan.jobFanOut("test", [], () => ["x", () => undefined]), /duplicate job group test/);
});

test("jobFanOut over no items gives an empty group that blocks nothing", () => {
  const plan = new Plan();
  const none = plan.jobFanOut("none", [] as string[], (item) => [item, () => undefined]);
  plan.job("after", () => undefined).needs(none);
  assert.deepEqual(none.members, []);
  assert.deepEqual(plan.toDoc().jobs.map((job) => [job.id, job.deps ?? []]), [["after", []]]);
});

test("generators fan out with jobFanOut", async () => {
  const plan = new Plan();
  const source = plan.job("source", () => ["a", "b"]);
  const generator = source.generate((generated, output) => {
    generated.jobFanOut("shards", output, (shard) => [`shard-${shard}`, () => shard]);
  });
  const closure = plan.findClosure(generator.id);
  if (closure?.kind !== "generate") throw new Error("missing generator closure");
  const generated = new Generated(source, generator.id, plan);
  await closure.fn(generated, ["a", "b"], {} as Context);
  assert.deepEqual(
    generated.toDoc().jobs.map((job) => [job.id, job.deps, job.groups]),
    [
      ["shard-a", ["source"], [generator.id, "shards"]],
      ["shard-b", ["source"], [generator.id, "shards"]],
    ],
  );
});

test("builder forwards graph declarations and preserves host-owned ceilings", () => {
  const cycle = new Plan();
  cycle.job("a", () => undefined).needs("b");
  cycle.job("b", () => undefined).needs("a");
  assert.equal(cycle.toDoc().jobs.length, 2);
  const absent = new Plan();
  absent.job("a", () => undefined).needs("ghost");
  assert.equal(absent.toDoc().jobs.length, 1);
  const p = new Plan();
  const j = p.job("j");
  j.step("a", () => undefined)
    .needs("b")
    .result();
  j.step("b", () => undefined)
    .needs("a")
    .result();
  assert.throws(() => p.toDoc(), /result step/);
  assert.throws(() => p.job("j"), /duplicate job/);
  j.retry(-1);
  j.timeout(1.1);
  j.needsTools("host-added-tool");
  const limits = new Plan();
  limits
    .job("j", () => undefined)
    .retry(11)
    .memo(() => "key", { ttlMs: 31 * 86400000 });
  assert.equal(limits.toDoc().jobs[0]?.retry?.attempts, 11);
  assert.equal(limits.toDoc().jobs[0]?.memo?.ttl_ms, 31 * 86400000);
});


test("refs retain edges, max age and absence behavior", async () => {
  const plan = new Plan();
  const producer = plan.job("producer", () => 42);
  const direct = refTo(producer);
  const previous = refToLastRun<number>("build", "producer", { maxAgeMs: 0 });
  plan.job("consumer", () => undefined).references(previous);
  assert.deepEqual(plan.toDoc().jobs[1]?.pipeline_refs, [{ pipeline: "build", job: "producer" }]);
  assert.equal(previous.maxAgeMs, 0);
  assert.equal(await direct.get({ output: async () => 42 } as unknown as Context), 42);
  assert.equal(await direct.tryGet({ output: async () => undefined } as unknown as Context), undefined);
  assert.equal(
    await previous.tryGet({
      latest: async () => {
        throw new SDKError("absent", { code: "not_found" });
      },
    } as unknown as Context),
    undefined,
  );
  const forbidden = Object.assign(new Error("forbidden"), { code: "forbidden" });
  await assert.rejects(
    previous.tryGet({
      latest: async () => {
        throw forbidden;
      },
    } as unknown as Context),
    forbidden,
  );
});

test("graph declarations reach the host while cross-plan groups fail locally", () => {
  const plan = new Plan();
  const job = plan.job("job");
  job.step("one", () => undefined).needs("two");
  job.step("two", () => undefined).needs("one");
  assert.equal(plan.toDoc().jobs.length, 1);
  const elsewhere = new Plan().job("elsewhere", () => undefined);
  assert.throws(() => plan.groupJobs("other", elsewhere), /another plan/);
  const otherStep = new Plan().job("other").step("elsewhere", () => undefined);
  assert.throws(() => job.groupSteps("other", otherStep), /another job/);
  const waiting = new Plan();
  waiting.job("wait", () => undefined).needsGenerated(elsewhere.generate(() => undefined));
  assert.equal(waiting.toDoc().jobs.length, 1);
});

test("argument declarations reach the host and wire copies do not mutate declarations", () => {
  const plan = new Plan();
  plan.job("first", () => undefined).withArgs({ name: "arg", type: "string" });
  plan.job("second", () => undefined).withArgs({ name: "arg", type: "string" });
  assert.equal(plan.toDoc().jobs.length, 2);
  const single = new Plan();
  const j = single
    .job("work", () => undefined)
    .env("KEY", "original")
    .artifacts("out/*");
  const doc = single.toDoc();
  doc.jobs[0]!.env!.KEY!.value = "changed";
  doc.jobs[0]!.artifacts!.push("another");
  assert.deepEqual(j.toSpec().env, { KEY: { value: "original" } });
  assert.deepEqual(j.toSpec().artifacts, ["out/*"]);
});

test("group execution policy reaches every member without losing tool selectors", () => {
  const plan = new Plan();
  const source = plan.job("source", () => undefined);
  const a = plan.job("a", () => undefined),
    b = plan.job("b", () => undefined);
  const upstream = plan.job("upstream", () => undefined);
  const gen = source.generate(() => undefined);
  const group = plan.groupJobs("group", a, b);
  const predicate = () => false;
  const before = () => {};
  const verify = () => {};
  const after = () => {};
  const memo = () => "key";
  group
    .needs(upstream)
    .needsIfPresent("absent")
    .needsGenerated(gen)
    .retry(2, { backoffMs: 37 })
    .timeout(0)
    .noProgressTimeout(0)
    .cores(2)
    .memoryGB(2)
    .skipIf(predicate, { budgetMs: 0 })
    .beforeRun(before)
    .verify(verify)
    .afterRun(after)
    .memo(memo, { ttlMs: 0 })
    .cache(npm())
    .artifacts("out/*")
    .consumes(source, { into: "inputs" })
    .concurrency(new ConcurrencyGroup("cap"), 2)
    .prefers("os=linux")
    .inline()
    .continueOnError()
    .env("CI", "true", startup());
  const [first, second] = plan.toDoc().jobs.filter(job => job.id === "a" || job.id === "b");
  assert.ok(first && second);
  const { id: _firstID, closures: firstClosures, ...firstFields } = first;
  const { id: _secondID, closures: secondClosures, ...secondFields } = second;
  assert.deepEqual(firstFields, secondFields);
  assert.deepEqual(Object.keys(firstClosures!).sort(), Object.keys(secondClosures!).sort());
  assert.equal(first.inline, true);
  assert.equal(first.timeout_ms, 0);
  assert.equal(first.skip_if_budget_ms, 0);
  assert.equal(first.cores, 2);
  assert.equal(first.memory_bytes, 2147483648);
  for (const member of [a, b]) {
    const spec = member.toSpec();
    assert.deepEqual(spec.deps, ["upstream", "source"]);
    assert.deepEqual(spec.deps_if_present, ["absent"]);
    assert.deepEqual(spec.needs_generated, [gen.id]);
    assert.equal(spec.no_progress_timeout_ms, 0);
    assert.deepEqual(spec.retry, { attempts: 2, backoff_ms: 37 });
    assert.deepEqual(spec.memo, { ttl_ms: 0 });
    assert.deepEqual(spec.caches, [{ name: "npm", resolver: "npm", key_files: ["package-lock.json"] }]);
    assert.deepEqual(spec.artifacts, ["out/*"]);
    assert.deepEqual(spec.consumes, [{ producer: "source", into: "inputs" }]);
    assert.deepEqual(spec.concurrency, [{ group: "cap", cost: 2 }]);
    assert.deepEqual(spec.prefers, ["os=linux"]);
    assert.equal(spec.continue_on_error, true);
    assert.deepEqual(spec.env, { CI: { value: "true", startup: true } });
    assert.deepEqual(spec.closures, {
      skip_if: [member.id + "/skip_if/0"], before_run: [member.id + "/before_run/0"],
      verify: member.id + "/verify/0", after_run: [member.id + "/after_run/0"], memo_key: member.id + "/memo_key/0",
    });
    const callbacks = member.closures();
    for (const [kind, fn] of [["skip_if", predicate], ["before_run", before], ["verify", verify], ["after_run", after], ["memo_key", memo]] as const) {
      const closure = callbacks.find(closure => closure.kind === kind);
      assert.ok(closure && closure.kind !== "generate");
      assert.equal(closure.fn, fn);
    }
  }
});

test("sealed declarations reject predicate mutations while accepting fresh expansion code", async () => {
  const plan = new Plan();
  const job = plan.job("job");
  const step = job.step("step", () => undefined);
  job.skipIf(() => {
    job.optional();
    return false;
  });
  const generator = job.generate((g) => {
    g.job("added", () => undefined);
  });
  plan.toDoc();
  plan.seal();
  const mutations = [
    () => plan.job("new"),
    () => plan.priority(3),
    () => plan.checkout({ tags: true }),
    () => job.needs("later"),
    () => job.step("new", () => undefined),
    () => job.generate(() => {}),
    () => job.withArgs({ name: "new", type: "string" }),
    () => step.risk("prod"),
    () => step.result(),
  ];
  for (const mutate of mutations) assert.throws(mutate, (error) => error instanceof SDKError && error.code === "plan_drift");
  const predicate = plan.findClosure("job/skip_if/0");
  assert.ok(predicate?.kind === "skip_if");
  assert.throws(() => predicate.fn({} as Context), /declarations cannot change/);
  const generated = new Generated(job, generator.id, plan);
  generated.job("added", () => 1);
  plan.insert(generated);
  assert.throws(() => generated.job("later"), /declarations cannot change/);
  assert.equal(plan.toDoc().jobs.length, 2);
});

test("child targets compose parent and explicit repositories", () => {
  const plan = new Plan();
  plan.job("release", () => undefined).startsChildren("deploy").startsChildrenIn("gh:123", "publish").startsChildren("smoke");
  assert.deepEqual(plan.toDoc().jobs[0]!.children, [
    { pipeline: "deploy" }, { pipeline: "publish", repository: "gh:123" }, { pipeline: "smoke" },
  ]);
});


test("runner label declarations leave normalization to the host", () => {
  const plan = new Plan();
  plan.job("build", () => {}).requires("", " gpu ", "gpu", "gpu").prefers("", " fast ", "fast");
  const job = plan.toDoc().jobs[0];
  assert.deepEqual(job?.requires, ["", " gpu ", "gpu", "gpu"]);
  assert.deepEqual(job?.prefers, ["", " fast ", "fast"]);
});

test("every cache resolver the SDK emits is one the host accepts", () => {
  const schema = JSON.parse(
    readFileSync(new URL("../../../internal/nodeproto/conformance/testdata/v2-documents.schema.json", import.meta.url), "utf8"),
  );
  const accepted: string[] = schema.$defs.CacheSpec.properties.resolver.enum;
  const plan = new Plan();
  plan.job("build", () => 1).cache(goModules(), npm());
  const resolvers = plan.toDoc().jobs[0]!.caches!.map((cache) => cache.resolver);
  assert.deepEqual(resolvers.filter((resolver) => !accepted.includes(resolver!)), []);
});


test("cache directory scopes drop a trailing slash without slowing on long separator runs", () => {
  const cases = [
    ["web/node_modules", "web/node_modules", "node_modules"],
    ["./web/node_modules/", "web/node_modules", "node_modules"],
    ["a///", "a", "a"],
    ["///a///b///", "/a/b", "b"],
    ["a\n/", "a\n/", "a\n"],
    ["/", "/", ""],
    ["//", "/", ""],
    ["", ".", "."],
    [`a${"/".repeat(100_000)}b`, "a/b", "b"],
    [`a${"/".repeat(100_000)}`, "a", "a"],
  ] as const;
  const plan = new Plan();
  const started = performance.now();
  const job = plan.job("build", () => 1).cache(...cases.map(([path]) => dir(path)));
  assert.ok(performance.now() - started < 1000);
  assert.deepEqual(
    job.toSpec().caches!.map((cache) => [cache.key_scope, cache.name]),
    cases.map(([, scope, name]) => [scope, name]),
  );
});

test("latest reference trust opt-out is declared", () => {
  const plan = new Plan();
  const previous = refToLastRun<number>("build", "producer", { fromAnyRun: true });
  plan.job("consumer", () => undefined).references(previous);
  assert.deepEqual(plan.toDoc().jobs[0]?.pipeline_refs, [{ pipeline: "build", job: "producer", from_any_run: true }]);
  assert.equal(previous.fromAnyRun, true);
  assert.equal(refToLastRun<number>("build", "producer").fromAnyRun, undefined);
});

test("trusted latest reference is declared and exclusive", () => {
  const plan = new Plan();
  const trusted = refToLastRun<number>("gate", "record-tree", { fromProvenRunAtCommit: true });
  plan.job("consumer", () => undefined).references(trusted);
  assert.deepEqual(plan.toDoc().jobs[0]?.pipeline_refs, [{ pipeline: "gate", job: "record-tree", from_proven_run: true }]);
  const conflicting=refToLastRun<number>("gate","record-tree",{fromAnyRun:true,fromProvenRunAtCommit:true});
  assert.equal(conflicting.fromAnyRun,true);assert.equal(conflicting.fromProvenRunAtCommit,true);
});

test("memoryGB refuses a value that is not a positive, finite number", () => {
  for (const gb of [NaN, Infinity, -Infinity, 0, -1, 2 ** -40]) {
    const plan = new Plan();
    const job = plan.job("build", () => 1);
    assert.throws(() => job.memoryGB(gb), /job build memory request .* must be a positive, finite number of gigabytes/, String(gb));
    assert.equal(plan.toDoc().jobs[0]?.memory_bytes, undefined);
  }
});
