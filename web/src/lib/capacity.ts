import type { SizingDetail, SizingSelection } from "./api";

const CHARGE_BASIS_LABELS: Record<string, string> = {
  sustained_p95: "sustained p95",
  peak_p95: "peak p95 (profile predates sustained figures)",
  prev_charge: "previous version's charge",
  cold_start: "cold-start default",
};

export function chargeBasisLabel(basis: string): string {
  return CHARGE_BASIS_LABELS[basis] || basis;
}

export type CapacitySortKey =
  "pipeline" | "charge" | "memory" | "samples" | "duration";

export function sortSizing(
  rows: SizingDetail[],
  key: CapacitySortKey,
  ascending: boolean,
): SizingDetail[] {
  const dir = ascending ? 1 : -1;
  const value = (p: SizingDetail): number => {
    switch (key) {
      case "charge":
        return p.charge.cores;
      case "memory":
        return p.charge.memory_bytes;
      case "samples":
        return p.rollup?.sample_count ?? -1;
      case "duration":
        return p.rollup?.p50_duration_ns ?? -1;
      default:
        return 0;
    }
  };
  return [...rows].sort((a, b) => {
    if (key === "pipeline") return dir * a.pipeline.localeCompare(b.pipeline);
    const delta = value(a) - value(b);
    return delta !== 0 ? dir * delta : a.pipeline.localeCompare(b.pipeline);
  });
}

export function rankLabel(sel: SizingSelection): string {
  if (sel.unmeasured || sel.count === 0) return "no samples";
  const pct = Math.round(sel.percentile * 100);
  return `p${pct} = rank ${sel.rank} of ${sel.count}`;
}

export function mismatchNote(sel: SizingSelection, label: string): string {
  if (sel.matches || sel.unmeasured || sel.count === 0) return "";
  return `Stored ${label} is ${sel.stored}, but the window ranks ${sel.value} at ${rankLabel(sel)}. The charge and its samples disagree.`;
}
