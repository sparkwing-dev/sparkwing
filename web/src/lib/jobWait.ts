import type { Node, Run } from "./api";
import { fmtMs } from "./timeFormat";

// jobWaitText is why a job waits and its whole wait, or how long a started job waited.
export function jobWaitText(node: Pick<Node, "status_detail" | "waiting_since" | "waited_ms">, now = Date.now()): string {
  let waited = "";
  if (node.waiting_since) {
    waited = `waited ${fmtMs(Math.max(0, now - Date.parse(node.waiting_since)))} so far`;
  } else if (node.waited_ms && node.waited_ms >= 1000) {
    waited = `waited ${fmtMs(node.waited_ms)} to start`;
  }
  if (node.status_detail && waited) return `${node.status_detail} (${waited})`;
  return node.status_detail || waited;
}

// waitingNode is the longest-waiting job of an unfinished run in which no job is executing, as in the CLI.
export function waitingNode(run: Pick<Run, "finished_at">, nodes: Node[]): Node | undefined {
  if (run.finished_at || nodes.some((node) => node.status === "running" && !node.waiting_since)) return undefined;
  return nodes
    .filter((node) => node.waiting_since)
    .sort((a, b) => Date.parse(a.waiting_since!) - Date.parse(b.waiting_since!))[0];
}
