"use client";

import { useEffect, useState } from "react";
import {
  type Capabilities,
  type Me,
  type NoTeamMe,
  type WaitlistedMe,
  getCapabilities,
  getMe,
  teamsEnabled,
} from "./teams";

export type TeamState =
  | { status: "loading" }
  | { status: "single-team" }
  | { status: "ready"; me: Me; caps: Capabilities | null }
  | { status: "no-team"; me: NoTeamMe; caps: Capabilities | null }
  | { status: "waitlisted"; me: WaitlistedMe }
  | { status: "operator" }
  | { status: "unavailable" };

let loaded: Promise<TeamState> | null = null;
const listeners = new Set<(s: TeamState) => void>();

async function readTeamState(): Promise<TeamState> {
  let caps: Capabilities | null;
  try {
    caps = await getCapabilities();
  } catch {
    // Any failed capabilities read is the unavailable state, which every page renders and the next mount retries.
    return { status: "unavailable" };
  }
  if (!teamsEnabled(caps)) return { status: "single-team" };
  const me = await getMe();
  if (me.kind === "member") return { status: "ready", me: me.me, caps };
  if (me.kind === "no-team") return { status: "no-team", me: me.me, caps };
  if (me.kind === "waitlisted") return { status: "waitlisted", me: me.me };
  return { status: me.kind };
}

// One read per page load is shared by the nav and the page beneath it. A failed
// read is not kept, so the next reader to mount asks again.
export function loadTeamState(): Promise<TeamState> {
  if (!loaded) {
    const read = readTeamState().then((state) => {
      if (state.status === "unavailable" && loaded === read) loaded = null;
      return state;
    });
    loaded = read;
  }
  return loaded;
}

// Re-reads /me after a change the nav shows, such as a rename or an accepted
// invitation, and hands the result to every mounted reader.
export async function refreshTeamState(): Promise<TeamState> {
  loaded = null;
  const next = await loadTeamState();
  publish(next);
  return next;
}

function publish(state: TeamState) {
  for (const fn of listeners) fn(state);
}

export function useTeamState(): TeamState {
  const [state, setState] = useState<TeamState>({ status: "loading" });
  useEffect(() => {
    let cancelled = false;
    const listener = (s: TeamState) => {
      if (!cancelled) setState(s);
    };
    listeners.add(listener);
    loadTeamState().then(publish);
    return () => {
      cancelled = true;
      listeners.delete(listener);
    };
  }, []);
  return state;
}
