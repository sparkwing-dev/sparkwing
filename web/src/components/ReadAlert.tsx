import type { ReactNode } from "react";

// ReadAlert says why a page's data could not be read, beside whatever the page
// last knew.
export default function ReadAlert({ children }: { children: ReactNode }) {
  return (
    <div role="alert" className="mb-3 rounded-lg border border-[var(--border)] bg-[var(--surface)] px-3 py-2 text-xs text-[var(--warning)]">
      {children}
    </div>
  );
}
