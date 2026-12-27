"use client";

import { useSyncExternalStore } from "react";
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
  | { status: "unavailable"; message: string };

const LOADING: TeamState = { status: "loading" };

let current: TeamState = LOADING;
let loaded: Promise<TeamState> | null = null;
const listeners = new Set<() => void>();

async function readTeamState(): Promise<TeamState> {
  try {
    const caps = await getCapabilities();
    if (!teamsEnabled(caps)) return { status: "single-team" };
    const me = await getMe();
    if (me.kind === "member") return { status: "ready", me: me.me, caps };
    if (me.kind === "no-team") return { status: "no-team", me: me.me, caps };
    if (me.kind === "waitlisted") return { status: "waitlisted", me: me.me };
    return { status: me.kind };
  } catch (err) {
    // WaitlistGate shows any failed lookup in place of the page and asks again until one succeeds.
    return { status: "unavailable", message: err instanceof Error ? err.message : String(err) };
  }
}

// One read per page load is shared by the nav and the page beneath it. A failed
// read is not kept, so the next call asks again. A read that a refresh has
// overtaken is dropped: its answer predates the change the refresh was for.
export function loadTeamState(): Promise<TeamState> {
  if (loaded) return loaded;
  const read: Promise<TeamState> = readTeamState().then((state) => {
    if (loaded !== read) return state;
    if (state.status === "unavailable") loaded = null;
    current = state;
    for (const changed of listeners) changed();
    return state;
  });
  loaded = read;
  return read;
}

// Re-reads /me after a change the nav shows, such as a rename or an accepted
// invitation, and hands the result to every mounted reader.
export function refreshTeamState(): Promise<TeamState> {
  loaded = null;
  return loadTeamState();
}

export function subscribeTeamState(changed: () => void): () => void {
  listeners.add(changed);
  void loadTeamState();
  return () => {
    listeners.delete(changed);
  };
}

export function currentTeamState(): TeamState {
  return current;
}

export function useTeamState(): TeamState {
  return useSyncExternalStore(subscribeTeamState, currentTeamState, () => LOADING);
}
