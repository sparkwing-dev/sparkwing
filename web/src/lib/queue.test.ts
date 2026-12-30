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
  fmtLiveUsage,
  hasDaemon,
  humanBytes,
  queueRowID,
  resourceAvailable,
  trimFloat,
} from "./queue";

describe("trimFloat", () => {
  it("renders whole numbers bare and fractions to two places", () => {
    assert.equal(trimFloat(4), "4");
    assert.equal(trimFloat(4.5), "4.50");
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
  it("names the dimension and says nothing was subtracted", () => {
    const qs: QueueState = {
      resources: [
        { key: "cores", capacity: 8, held: 0, external_source: "measured" },
        { key: "memory", capacity: 16, held: 0, external_source: "unmeasured" },
      ],
    };
    assert.equal(
      externalUnmeasuredNote(qs),
      "External load is unmeasured on memory (host sensor unavailable); none was subtracted from available.",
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

describe("queueRowID", () => {
  it("keeps participant rows distinct when they share an owner run", () => {
    assert.equal(
      queueRowID({ run_id: "run-1", participant_id: "run-1/node-host/YnVpbGQ" }),
      "run-1/node-host/YnVpbGQ",
    );
    assert.equal(queueRowID({ run_id: "run-1" }), "run-1");
  });
});

describe("eventsLine", () => {
  it("summarizes grants with median wait and only the troubles that occurred", () => {
    const line = eventsLine({
      window_ms: 24 * 3_600_000,
      runs: 12,
      median_wait_ms: 3000,
      cancellations: 1,
    });
    assert.equal(
      line,
      "last 24h: 12 runs, median wait 3s, 1 cancellation",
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
      "External load is unmeasured on memory (host sensor unavailable); none was subtracted from available.",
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
