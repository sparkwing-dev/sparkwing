const mostUrgentFirst = [
  "failed", "approval_pending", "running", "claimed", "ready", "pending",
  "cancelled", "success", "memoized", "superseded", "skipped",
];

export function groupStatus(nodes: { status: string; outcome: string }[]): string {
  const states = nodes.map((node) => node.outcome || node.status);
  if (states.includes("failed")) return "failed";
  return states.find((state) => !mostUrgentFirst.includes(state))
    ?? mostUrgentFirst.find((state) => states.includes(state))
    ?? "pending";
}
