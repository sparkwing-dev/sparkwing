"use client";

import { type ReactNode, useEffect } from "react";
import { usePathname } from "next/navigation";
import { FirstTeamNotice, Notice, WaitlistNotice } from "@/components/TeamShell";
import { startPoll } from "@/lib/poll";
import { loadTeamState, useTeamState } from "@/lib/useTeam";

// Soon enough that a recovered controller brings the page back on its own, and one small read
// per tab is little for a struggling one to answer.
const RETRY_MS = 5_000;

// Operator routes have their own authority checks and need no customer team.
export default function WaitlistGate({ children }: { children: ReactNode }) {
  const state = useTeamState();
  const pathname = usePathname();
  const unavailable = state.status === "unavailable";
  useEffect(() => (unavailable ? startPoll(loadTeamState, RETRY_MS) : undefined), [unavailable]);
  if (pathname === "/operator" || pathname.startsWith("/operator/")) return children;
  if (state.status === "unavailable") {
    return (
      <Notice>
        <span role="alert">{state.message} Retrying automatically.</span>
      </Notice>
    );
  }
  if (pathname === "/account") return children;
  if (state.status === "loading") return <Notice>Loading…</Notice>;
  if (state.status === "waitlisted") return <WaitlistNotice me={state.me} />;
  if (state.status === "no-team" && pathname !== "/team/new") {
    return <FirstTeamNotice me={state.me} />;
  }
  return children;
}
