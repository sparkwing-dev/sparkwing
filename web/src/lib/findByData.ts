type DataAttribute = "find-key" | "log-node-id" | "node-id" | "resource-node-id" | "run-id" | "step-id";

export function findByData(
  root: ParentNode | null,
  attribute: DataAttribute,
  value: string,
): Element | null {
  return root?.querySelector(`[data-${attribute}="${CSS.escape(value)}"]`) ?? null;
}
