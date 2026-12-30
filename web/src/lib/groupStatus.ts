// What a reader of a collapsed group most needs to know comes first.
const mostUrgentFirst = [
  "failed", "approval_pending", "running", "claimed", "ready", "pending",
  "cancelled", "success", "memoized", "superseded", "skipped",
];

// groupStatus is the state of the job that matters most in a group. Only a
// failure outranks a state this page does not know, which is shown as it is.
export function groupStatus(nodes: { status: string; outcome: string }[]): string {
  const states = nodes.map((node) => node.outcome || node.status);
  if (states.includes("failed")) return "failed";
  return states.find((state) => !mostUrgentFirst.includes(state))
    ?? mostUrgentFirst.find((state) => states.includes(state))
    ?? "pending";
}
