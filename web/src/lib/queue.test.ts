import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { QueueHolder, QueueResource, QueueState } from "./api";
import {
  daemonUptimeLabel,
  eventsLine,
  externalCell,
  externalUnmeasuredNote,
  fmtCost,
  fmtDuration,
  fmtETA,
  fmtHolderCost,
  fmtLiveUsage,
  groupHolders,
  hasDaemon,
  humanBytes,
  queueLifecycleConnections,
  queueLifecycleHolders,
  queueLifecycleRows,
  queueRowID,
  resourceAvailable,
  trimFloat,
} from "./queue";

describe("trimFloat", () => {
  it("preserves whole cores and millicore precision", () => {
    assert.equal(trimFloat(4), "4");
    assert.equal(trimFloat(4.5), "4.50");
    assert.equal(trimFloat(0.001), "0.001");
  });
});

describe("humanBytes", () => {
  it("scales bytes to the largest unit", () => {
    assert.equal(humanBytes(512), "512 B");
    assert.equal(humanBytes(2 * 1024 * 1024), "2.0 MiB");
    assert.equal(humanBytes(3 * 1024 * 1024 * 1024), "3.0 GiB");
  });
});

describe("fmtCost", () => {
  it("renders cores, adding memory only when charged", () => {
    assert.equal(fmtCost({ cores: 2 }), "2 cores");
    assert.equal(
      fmtCost({ cores: 1.5, memory_bytes: 1024 * 1024 * 1024 }),
      "1.50 cores, 1.0 GiB",
    );
  });
  it("treats a missing charge as zero cores", () => {
    assert.equal(fmtCost(undefined), "0 cores");
  });
});

describe("fmtHolderCost", () => {
  it("dashes an attached child that rides its parent lease", () => {
    const child: QueueHolder = {
      run_id: "c",
      parent: "p",
      elapsed_ms: 0,
      resources: { cores: 2 },
    };
    assert.equal(fmtHolderCost(child), "-");
  });
  it("charges a top-level holder its own cost", () => {
    const h: QueueHolder = {
      run_id: "p",
      elapsed_ms: 0,
      resources: { cores: 2 },
    };
    assert.equal(fmtHolderCost(h), "2 cores");
  });
});

describe("fmtDuration", () => {
  it("rounds to whole seconds and collapses to compact units", () => {
    assert.equal(fmtDuration(0), "-");
    assert.equal(fmtDuration(3200), "3s");
    assert.equal(fmtDuration(90_000), "1m 30s");
    assert.equal(fmtDuration(120_000), "2m");
    assert.equal(fmtDuration(3_600_000), "1h");
    assert.equal(fmtDuration(3_900_000), "1h 5m");
  });
});

describe("fmtETA", () => {
  it("shows now, a span, or a dash when no estimate exists", () => {
    assert.equal(fmtETA(null), "-");
    assert.equal(fmtETA(undefined), "-");
    assert.equal(fmtETA(0), "now");
    assert.equal(fmtETA(5000), "5s");
  });
});

describe("resourceAvailable", () => {
  it("uses the ledger under a budget below machine headroom", () => {
    const cores = {
      key: "cores",
      capacity: 2,
      held: 0,
      reserved: 2.8,
      external: 8.61,
      available: 2,
    };
    assert.equal(resourceAvailable(cores), 2);
    assert.equal(
      resourceAvailable({ ...cores, held: 1.999, available: 0.001 }),
      0.001,
    );
  });
  it("uses headroom-aware available for host dimensions", () => {
    assert.equal(
      resourceAvailable({
        key: "cores",
        capacity: 8,
        held: 2,
        reserved: 1,
        external: 3,
        available: 2,
      }),
      2,
    );
  });
  it("falls back to capacity-minus-held for semaphores and old daemons", () => {
    assert.equal(resourceAvailable({ key: "deploy", capacity: 3, held: 1 }), 2);
    assert.equal(resourceAvailable({ key: "cores", capacity: 4, held: 1 }), 3);
  });
  it("floors a negative remainder at zero", () => {
    assert.equal(resourceAvailable({ key: "deploy", capacity: 1, held: 3 }), 0);
  });
});

describe("externalCell", () => {
  const row = { key: "memory", capacity: 17179869184, held: 0, external: 0 };
  const fmt = (_key: string, v: number) => `${v} B`;

  it("displays unresolved pressure when the sensor cannot measure ownership", () => {
    const row = {
      key: "cores",
      capacity: 2,
      held: 0,
      external: 1.5,
      unresolved: 1.25,
      external_source: "unmeasured",
    };
    assert.equal(externalCell(row, (_, n) => String(n)), "1.5 (1.25 unresolved)");
  });
  it("prints the word for a dimension nobody read", () => {
    assert.equal(
      externalCell({ ...row, external_source: "unmeasured" }, fmt),
      "unmeasured",
    );
  });
  it("prints the figure for a measured dimension", () => {
    assert.equal(
      externalCell({ ...row, external_source: "measured" }, fmt),
      "0 B",
    );
  });
  it("prints the figure for a daemon that predates the field", () => {
    assert.equal(externalCell(row, fmt), "0 B");
  });
  it("leaves semaphore rows alone", () => {
    assert.equal(
      externalCell({ key: "deploy", capacity: 1, held: 0 }, fmt),
      "-",
    );
  });
});

describe("externalUnmeasuredNote", () => {
  it("names the dimension with an unavailable sensor", () => {
    const qs: QueueState = {
      resources: [
        { key: "cores", capacity: 8, held: 0, external_source: "measured" },
        { key: "memory", capacity: 16, held: 0, external_source: "unmeasured" },
      ],
    };
    assert.equal(
      externalUnmeasuredNote(qs),
      "External load is unmeasured on memory (host sensor unavailable).",
    );
  });
  it("stays quiet when every dimension was measured", () => {
    const qs: QueueState = {
      resources: [
        { key: "cores", capacity: 8, held: 0, external_source: "measured" },
      ],
    };
    assert.equal(externalUnmeasuredNote(qs), "");
  });
  it("stays quiet when the operator already turned external accounting off", () => {
    const qs: QueueState = {
      ignore_external: true,
      resources: [
        { key: "memory", capacity: 16, held: 0, external_source: "unmeasured" },
      ],
    };
    assert.equal(externalUnmeasuredNote(qs), "");
  });
});

describe("groupHolders", () => {
  it("nests attached children under their parent", () => {
    const holders: QueueHolder[] = [
      { run_id: "p", elapsed_ms: 0, resources: { cores: 2 } },
      { run_id: "c1", parent: "p", elapsed_ms: 0, resources: {} },
      { run_id: "c2", parent: "p", elapsed_ms: 0, resources: {} },
      { run_id: "q", elapsed_ms: 0, resources: { cores: 1 } },
    ];
    const groups = groupHolders(holders);
    assert.equal(groups.length, 2);
    assert.equal(groups[0].holder.run_id, "p");
    assert.deepEqual(
      groups[0].children.map((c) => c.run_id),
      ["c1", "c2"],
    );
    assert.equal(groups[1].holder.run_id, "q");
  });
  it("promotes an orphaned child whose parent is absent", () => {
    const holders: QueueHolder[] = [
      { run_id: "c", parent: "gone", elapsed_ms: 0, resources: { cores: 1 } },
    ];
    const groups = groupHolders(holders);
    assert.equal(groups.length, 1);
    assert.equal(groups[0].holder.run_id, "c");
    assert.equal(groups[0].children.length, 0);
  });
  it("keeps participant rows distinct when they share an owner run", () => {
    const holders: QueueHolder[] = [
      {
        run_id: "run-1",
        participant_id: "run-1/node-host/YnVpbGQ",
        elapsed_ms: 0,
        resources: { cores: 1 },
      },
      {
        run_id: "run-1",
        participant_id: "run-1/node-semaphore/YnVpbGQ",
        elapsed_ms: 0,
        resources: {},
      },
      {
        run_id: "run-1",
        participant_id: "child-key",
        parent: "run-1",
        parent_participant_id: "run-1/node-host/YnVpbGQ",
        elapsed_ms: 0,
        resources: {},
      },
    ];
    const groups = groupHolders(holders);
    assert.equal(groups.length, 2);
    assert.deepEqual(
      groups.map((g) => queueRowID(g.holder)),
      ["run-1/node-host/YnVpbGQ", "run-1/node-semaphore/YnVpbGQ"],
    );
    assert.deepEqual(groups[0].children.map(queueRowID), ["child-key"]);
    assert.deepEqual(groups[1].children.map(queueRowID), []);
  });
});

describe("queueLifecycleRows", () => {
  it("hides an orchestration lease while its active node waits", () => {
    const holders: QueueHolder[] = [
      {
        run_id: "run-1",
        elapsed_ms: 90_000,
        resources: {},
        semaphores: ["gate"],
        stalled: true,
        admission_waiting: true,
        active_waiter_participant_ids: ["run-1/node-host/YnVpbGQ"],
      },
      {
        run_id: "other",
        elapsed_ms: 30_000,
        resources: { cores: 1 },
      },
    ];
    const visible = queueLifecycleRows(holders, [
      {
        run_id: "run-1",
        participant_id: "run-1/node-host/YnVpbGQ",
        display_run_id: "run-1/build",
        position: 1,
        resources: { cores: 6 },
        waiting_ms: 30_000,
      },
    ]);
    assert.deepEqual(
      visible.map((h) => h.run_id),
      ["other"],
    );
  });

  it("keeps a genuinely idle holder visible", () => {
    const holder: QueueHolder = {
      run_id: "wedged",
      elapsed_ms: 90_000,
      resources: {},
      stalled: true,
      connection_only: true,
    };
    assert.deepEqual(queueLifecycleRows([holder], []), [holder]);
  });
});

describe("queueLifecycleHolders", () => {
  it("counts a running pipeline once", () => {
    const holders: QueueHolder[] = [
      {
        run_id: "run-active",
        pipeline: "pre-push",
        elapsed_ms: 12_000,
        resources: {},
        connection_only: true,
      },
      {
        run_id: "run-active",
        participant_id: "run-active/node-host/dGVzdA",
        display_run_id: "run-active/pre-push",
        pipeline: "pre-push",
        elapsed_ms: 12_000,
        resources: { cores: 4 },
      },
    ];
    assert.deepEqual(queueLifecycleHolders(holders, []).map(queueRowID), [
      "run-active/node-host/dGVzdA",
    ]);
  });

  it("counts a lease the daemon left unmarked", () => {
    const holders: QueueHolder[] = [
      {
        run_id: "run-gate",
        elapsed_ms: 5_000,
        resources: {},
        semaphores: ["deploy"],
      },
    ];
    assert.deepEqual(queueLifecycleHolders(holders, []).map(queueRowID), [
      "run-gate",
    ]);
  });

  it("leaves an idle connection-only lease out of the count", () => {
    const holder: QueueHolder = {
      run_id: "wedged",
      elapsed_ms: 90_000,
      resources: {},
      stalled: true,
      connection_only: true,
    };
    assert.deepEqual(queueLifecycleHolders([holder], []), []);
  });
});

describe("queueLifecycleConnections", () => {
  it("takes the lease the holder table leaves out", () => {
    const holders: QueueHolder[] = [
      {
        run_id: "run-active",
        pipeline: "pre-push",
        elapsed_ms: 12_000,
        resources: {},
        connection_only: true,
      },
      {
        run_id: "run-active",
        participant_id: "run-active/node-host/dGVzdA",
        display_run_id: "run-active/pre-push",
        pipeline: "pre-push",
        elapsed_ms: 12_000,
        resources: { cores: 4 },
      },
    ];
    assert.deepEqual(queueLifecycleConnections(holders).map(queueRowID), [
      "run-active",
    ]);
  });

  it("lists an orchestration lease whose node is queued", () => {
    const holders: QueueHolder[] = [
      {
        run_id: "run-1",
        elapsed_ms: 90_000,
        resources: {},
        connection_only: true,
        admission_waiting: true,
        active_waiter_participant_ids: ["run-1/node-host/YnVpbGQ"],
      },
    ];
    const waiters = [
      {
        run_id: "run-1",
        participant_id: "run-1/node-host/YnVpbGQ",
        position: 1,
        resources: { cores: 6 },
        waiting_ms: 30_000,
      },
    ];
    assert.deepEqual(queueLifecycleHolders(holders, waiters), []);
    assert.deepEqual(queueLifecycleConnections(holders).map(queueRowID), [
      "run-1",
    ]);
  });
});

describe("eventsLine", () => {
  it("summarizes grants with median wait and only the troubles that occurred", () => {
    const line = eventsLine({
      window_ms: 24 * 3_600_000,
      runs: 12,
      median_wait_ms: 3000,
      evictions: [{ key: "deploy", count: 2 }],
      cancellations: 1,
    });
    assert.equal(
      line,
      "last 24h: 12 runs, median wait 3s, 2 evictions (key: deploy), 1 cancellation",
    );
  });
  it("shows a zero median as 0s, not a dash, when runs occurred", () => {
    const line = eventsLine({
      window_ms: 24 * 3_600_000,
      runs: 3,
      median_wait_ms: 0,
    });
    assert.equal(line, "last 24h: 3 runs, median wait 0s");
  });
  it("includes contended runs when the daemon reports them", () => {
    const line = eventsLine({
      window_ms: 3_600_000,
      runs: 0,
      median_wait_ms: 0,
      contended: 2,
    });
    assert.equal(line, "last 1h: 0 runs, 2 contended");
  });
  it("is empty for a quiet or absent window", () => {
    assert.equal(eventsLine(null), "");
    assert.equal(
      eventsLine({ window_ms: 3_600_000, runs: 0, median_wait_ms: 0 }),
      "",
    );
  });
});

describe("daemonUptimeLabel", () => {
  it("names just-started and a rounded uptime", () => {
    assert.equal(daemonUptimeLabel({ daemon_uptime_ms: 500 }), "just started");
    assert.equal(daemonUptimeLabel({ daemon_uptime_ms: 90_000 }), "up 1m 30s");
    assert.equal(daemonUptimeLabel({}), "");
  });
});

describe("hasDaemon", () => {
  it("is false for the empty no-daemon payload", () => {
    assert.equal(hasDaemon({}), false);
    assert.equal(hasDaemon({ holders: [], waiters: [], resources: [] }), false);
  });
  it("is false for the controller's own concurrency groups alone", () => {
    assert.equal(
      hasDaemon({ resources: [{ key: "deploy", capacity: 1, held: 1 }] }),
      false,
    );
  });
  it("is true for the local controller's report of a running daemon", () => {
    const qs = JSON.parse(
      readFileSync(join(__dirname, "testdata", "queue.json"), "utf8"),
    ) as QueueState;
    assert.equal(hasDaemon(qs), true);
    assert.equal(daemonUptimeLabel(qs), "up 1h");
    assert.deepEqual(
      (qs.resources ?? []).map((r) => [r.key, resourceAvailable(r)]),
      [["cores", 1.5], ["memory", 11 * 2 ** 30]],
    );
    assert.equal(
      externalUnmeasuredNote(qs),
      "External load is unmeasured on memory (host sensor unavailable).",
    );
  });
});

describe("fmtLiveUsage", () => {
  it("shows current, peak, and average process measurements", () => {
    const holder: QueueHolder = {
      run_id: "job", elapsed_ms: 1, resources: { cores: 4 },
      usage: {
        cpu_measured: true, memory_measured: true,
        current_cpu_cores: 1, peak_cpu_cores: 2, average_cpu_cores: 1.5,
        current_memory_bytes: 1024, peak_memory_bytes: 2048, average_memory_bytes: 1536,
      },
    };
    assert.equal(fmtLiveUsage(holder, "cores"), "1 / 2 / 1.50");
    assert.equal(fmtLiveUsage(holder, "memory"), "1.0 KiB / 2.0 KiB / 1.5 KiB");
    holder.usage!.cpu_measured = false;
    assert.equal(fmtLiveUsage(holder, "cores"), "unmeasured");
    delete holder.usage;
    assert.equal(fmtLiveUsage(holder, "memory"), "unmeasured");
  });
});
