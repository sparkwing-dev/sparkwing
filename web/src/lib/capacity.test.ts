import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { SizingDetail, SizingExplanation, SizingPage, SizingSelection } from "./api";
import {
  chargeBasisLabel,
  mismatchNote,
  rankLabel,
  sortSizing,
} from "./capacity";

function profile(over: Partial<SizingDetail>): SizingDetail {
  return {
    pipeline: "demo",
    charge: {
      cores: 1,
      memory_bytes: 0,
      source: "measured",
      cores_basis: "sustained_p95",
    },
    rollup: null,
    jobs: [],
    ...over,
  };
}

function selection(
  over: Partial<SizingSelection>,
): SizingSelection {
  return {
    field: "sustained_cores",
    percentile: 0.95,
    rank: 10,
    count: 10,
    index: 9,
    value: 4,
    stored: 4,
    matches: true,
    ...over,
  };
}

describe("sortSizing", () => {
  const rows = [
    profile({
      pipeline: "b",
      charge: {
        cores: 2,
        memory_bytes: 5,
        source: "measured",
        cores_basis: "sustained_p95",
      },
    }),
    profile({
      pipeline: "a",
      charge: {
        cores: 8,
        memory_bytes: 1,
        source: "measured",
        cores_basis: "sustained_p95",
      },
    }),
    profile({
      pipeline: "c",
      charge: {
        cores: 2,
        memory_bytes: 9,
        source: "measured",
        cores_basis: "sustained_p95",
      },
    }),
  ];

  it("orders by charge, heaviest first", () => {
    assert.deepEqual(
      sortSizing(rows, "charge", false).map((p) => p.pipeline),
      ["a", "b", "c"],
    );
  });

  it("breaks ties by name so equal rows hold still", () => {
    assert.deepEqual(
      sortSizing(rows, "charge", true).map((p) => p.pipeline),
      ["b", "c", "a"],
    );
  });

  it("sorts by name without consulting the numbers", () => {
    assert.deepEqual(
      sortSizing(rows, "pipeline", true).map((p) => p.pipeline),
      ["a", "b", "c"],
    );
  });

  it("leaves the input array untouched", () => {
    sortSizing(rows, "charge", false);
    assert.equal(rows[0].pipeline, "b");
  });
});

describe("sizing the controller serves", () => {
  const fixture = <T,>(name: string): T =>
    JSON.parse(readFileSync(join(__dirname, "testdata", name), "utf8"));

  it("keeps an unmeasured pipeline apart from one measured at zero", () => {
    const { sizing } = fixture<SizingPage>("sizing.json");
    assert.deepEqual(sortSizing(sizing, "samples", false).map((p) => p.pipeline), ["hello", "fanout"]);
    const fanout = sizing.find((p) => p.pipeline === "fanout");
    assert.equal(fanout?.rollup, null);
    assert.equal(fanout?.jobs.find((job) => job.job_id === "idle")?.peak_cores, 0);
  });

  it("explains the charge from the samples it was ranked out of", () => {
    const explain = fixture<SizingExplanation>("sizing-explain.json");
    assert.equal(explain.sizing.pipeline, "hello");
    const picked = explain.samples[explain.selections.cores.index];
    assert.equal(picked.sustained_cores, explain.sizing.charge.cores);
  });
});

describe("rank reporting", () => {
  it("states a selection as rank arithmetic", () => {
    assert.equal(rankLabel(selection({})), "p95 = rank 10 of 10");
    assert.equal(
      rankLabel(selection({ count: 0, unmeasured: true })),
      "no samples",
    );
  });

  it("stays quiet when the window reproduces the stored charge", () => {
    assert.equal(mismatchNote(selection({}), "sustained cores"), "");
  });

  it("calls out a charge its own window does not support", () => {
    const note = mismatchNote(
      selection({ matches: false, stored: 9, value: 4 }),
      "sustained cores",
    );
    assert.match(note, /Stored sustained cores is 9/);
    assert.match(note, /disagree/);
  });
});

describe("labels", () => {
  it("spells out the basis a charge came from", () => {
    assert.equal(chargeBasisLabel("sustained_p95"), "sustained p95");
    assert.equal(chargeBasisLabel("unknown_basis"), "unknown_basis");
  });

});
