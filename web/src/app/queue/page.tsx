"use client";


import { useEffect, useRef, useState } from "react";
import Link from "next/link";
import {
  type QueueHolder,
  type QueueState,
  type QueueWaiter,
  getQueue,
} from "@/lib/api";
import {
  type HolderGroup,
  daemonUptimeLabel,
  driftNotes,
  eventsLine,
  externalCell,
  externalUnmeasuredNote,
  fmtAmount,
  fmtCost,
  fmtDuration,
  fmtETA,
  fmtHolderCost,
  fmtLiveUsage,
  groupHolders,
  hasDaemon,
  queueLifecycleConnections,
  queueLifecycleHolders,
  queueRowID,
  resourceAvailable,
} from "@/lib/queue";
import {
  appendHostPressureSample,
  startSerialPolling,
  type HostPressureSample,
} from "@/lib/resourceObservability";
import ReadAlert from "@/components/ReadAlert";
import HostPressureChart from "@/components/HostPressureChart";
import Tooltip from "@/components/Tooltip";
import { showsLocalAdmission } from "@/lib/navTabs";
import { useTeamState } from "@/lib/useTeam";

const POLL_MS = 3000;

export default function QueuePage() {
  const team = useTeamState();
  const localAdmission = showsLocalAdmission(team.status);
  const [qs, setQs] = useState<QueueState | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [pulse, setPulse] = useState(false);
  const [pressureHistory, setPressureHistory] = useState<
    HostPressureSample[]
  >([]);
  const pulseTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const previousRunning = useRef<boolean | null>(null);

  useEffect(() => {
    if (!localAdmission) return;
    const stop = startSerialPolling({
      load: getQueue,
      publish: (next) => {
        setQs(next);
        setLoadError(null);
        setPressureHistory((current) =>
          appendHostPressureSample(current, next, Date.now()),
        );
        const running = hasDaemon(next);
        if (previousRunning.current !== null && previousRunning.current !== running) {
          setPulse(true);
          if (pulseTimer.current) clearTimeout(pulseTimer.current);
          pulseTimer.current = setTimeout(() => setPulse(false), 600);
        }
        previousRunning.current = running;
      },
      fail: (e) =>
        setLoadError(`${e instanceof Error ? e.message : String(e)} Retrying automatically.`),
      intervalMS: POLL_MS,
      active: () => !document.hidden,
    });
    return () => {
      stop();
      if (pulseTimer.current) clearTimeout(pulseTimer.current);
    };
  }, [localAdmission]);

  if (!localAdmission) {
    return (
      <div className="flex-1 overflow-y-auto p-6 max-w-5xl mx-auto w-full">
        <h1 className="text-xl font-bold">Queue is local to a machine</h1>
        <p className="mt-3 text-sm text-[var(--muted)]">
          Runner availability is in <Link href="/cluster" className="text-[var(--accent)]">Fleet</Link>.
          Pending work is in <Link href="/runs" className="text-[var(--accent)]">Runs</Link>.
        </p>
      </div>
    );
  }

  return (
    <div className="flex-1 overflow-y-auto p-6 max-w-5xl mx-auto w-full">
      <Header qs={qs} failed={loadError !== null} pulse={pulse} />
      {loadError && <ReadAlert>{loadError}</ReadAlert>}
      {!qs ? (
        !loadError && <Skeleton />
      ) : !hasDaemon(qs) ? (
        !loadError && <EmptyState error={qs.daemon_error} />
      ) : (
        <QueueBody qs={qs} pressureHistory={pressureHistory} />
      )}
    </div>
  );
}

function Header({ qs, failed, pulse }: { qs: QueueState | null; failed: boolean; pulse: boolean }) {
  const waiterRows = qs?.waiters ?? [];
  const holders = queueLifecycleHolders(qs?.holders ?? [], waiterRows).length;
  const connections = queueLifecycleConnections(qs?.holders ?? []).length;
  const waiters = waiterRows.length;
  const running = !failed && qs != null && hasDaemon(qs);
  const version = qs?.daemon_version || "";
  const uptime = qs ? daemonUptimeLabel(qs) : "";
  const events = eventsLine(qs?.events);
  const clear = qs?.expected_clear_ms;
  return (
    <div className="mb-5">
      <div className="flex items-baseline justify-between mb-1">
        <div className="flex items-center gap-2">
          <h1 className="text-xl font-bold">Admission queue</h1>
          <Tooltip
            content={
              running
                ? "Live from the local admission daemon"
                : failed
                  ? "The admission queue could not be read"
                  : "No admission daemon running"
            }
          >
            <span
              className={`inline-block w-2 h-2 rounded-full cursor-default ${
                running
                  ? `bg-[var(--success)] ${pulse ? "animate-ping-once motion-reduce:animate-none" : ""}`
                  : "bg-[var(--muted)]"
              }`}
            />
          </Tooltip>
        </div>
        <span className="text-[10px] font-mono text-[var(--muted)]">
          refresh every {POLL_MS / 1000}s
        </span>
      </div>
      {running ? (
        <>
          <div className="text-sm text-[var(--muted)]">
            {holders} holding, {connections} connected, {waiters} queued
            {clear != null && clear > 0 ? (
              <> · clears in ~{fmtDuration(clear)}</>
            ) : null}
          </div>
          {(version || uptime) && (
            <div className="text-[11px] font-mono text-[var(--muted)] mt-0.5">
              daemon {version || "unknown"}
              {uptime ? `, ${uptime}` : ""}
            </div>
          )}
          {events && (
            <div className="text-[11px] font-mono text-[var(--muted)] mt-0.5">
              {events}
            </div>
          )}
        </>
      ) : null}
    </div>
  );
}

function QueueBody({
  qs,
  pressureHistory,
}: {
  qs: QueueState;
  pressureHistory: HostPressureSample[];
}) {
  const waiters = qs.waiters ?? [];
  const groups = groupHolders(queueLifecycleHolders(qs.holders ?? [], waiters));
  const connections = queueLifecycleConnections(qs.holders ?? []);
  const drifts = driftNotes(qs);
  return (
    <div className="flex flex-col gap-6">
      <HostPressureChart
        samples={pressureHistory}
        ignoreExternal={qs.ignore_external}
      />
      <ResourcesSection qs={qs} />
      <HoldersSection groups={groups} />
      {connections.length > 0 && (
        <ConnectionsSection connections={connections} />
      )}
      <WaitersSection waiters={waiters} />
      {drifts.length > 0 && (
        <div className="flex flex-col gap-2">
          {drifts.map((d) => (
            <Callout key={d.runID} tone="warning">
              <span className="font-mono text-violet-300">{d.runID}</span>:{" "}
              {d.warning}
            </Callout>
          ))}
        </div>
      )}
    </div>
  );
}

function Section({
  title,
  children,
}: {
  title: string;
  children: React.ReactNode;
}) {
  return (
    <div>
      <h2 className="text-xs font-bold uppercase tracking-wider text-[var(--muted)] mb-2">
        {title}
      </h2>
      {children}
    </div>
  );
}

function ResourcesSection({ qs }: { qs: QueueState }) {
  const rows = qs.resources ?? [];
  const unmeasured = externalUnmeasuredNote(qs);
  return (
    <Section title="Resources">
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <Th>Resource</Th>
              <Th right>Capacity</Th>
              <Th right>In use</Th>
              <Th right hideSm>
                Reserved
              </Th>
              <Th right hideSm>
                External
              </Th>
              <Th right>Available</Th>
            </tr>
          </thead>
          <tbody>
            {rows.length === 0 ? (
              <tr>
                <td
                  colSpan={6}
                  className="px-3 py-3 text-[var(--muted)] text-center"
                >
                  No resource dimensions reported.
                </td>
              </tr>
            ) : (
              rows.map((r) => {
                const host = r.key === "cores" || r.key === "memory";
                return (
                  <tr
                    key={r.key}
                    className="border-t border-[var(--border)] bg-[var(--surface)]"
                  >
                    <Td>
                      <span className="font-mono text-[var(--foreground)]">
                        {r.key}
                      </span>
                    </Td>
                    <Td right mono>
                      {fmtAmount(r.key, r.capacity)}
                    </Td>
                    <Td right mono>
                      {fmtAmount(r.key, r.held)}
                    </Td>
                    <Td right mono hideSm muted>
                      {host ? fmtAmount(r.key, r.reserved ?? 0) : "-"}
                    </Td>
                    <Td right mono hideSm muted>
                      {externalCell(r, fmtAmount)}
                    </Td>
                    <Td right mono>
                      <span
                        className={
                          resourceAvailable(r) <= 0
                            ? "text-[var(--warning)]"
                            : "text-[var(--success)]"
                        }
                      >
                        {fmtAmount(r.key, resourceAvailable(r))}
                      </span>
                    </Td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>
      <p className="mt-2 text-[11px] text-[var(--muted)]">
        Capacity, In use, and Available come from the budgeted ledger. Reserved
        and External describe the whole machine. By default, external CPU counts against
        the reserve first.
      </p>
      {unmeasured && (
        <div className="mt-2">
          <Callout tone="warning">{unmeasured}</Callout>
        </div>
      )}
    </Section>
  );
}

function HoldersSection({ groups }: { groups: HolderGroup[] }) {
  return (
    <Section title="Holders">
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <Th>Run</Th>
              <Th hideSm>Pipeline</Th>
              <Th hideSm>Repo</Th>
              <Th right>Elapsed</Th>
              <Th>Cost</Th>
              <Th>CPU cores<br /><span className="normal-case">now / peak / avg</span></Th>
              <Th>Memory<br /><span className="normal-case">now / peak / avg</span></Th>
              <Th hideSm>Semaphores</Th>
            </tr>
          </thead>
          <tbody>
            {groups.length === 0 ? (
              <tr>
                <td
                  colSpan={8}
                  className="px-3 py-3 text-[var(--muted)] text-center bg-[var(--surface)]"
                >
                  Nothing is holding admission.
                </td>
              </tr>
            ) : (
              groups.flatMap((g) => [
                <HolderRow key={queueRowID(g.holder)} h={g.holder} />,
                ...g.children.map((c) => (
                  <HolderRow key={queueRowID(c)} h={c} attached />
                )),
              ])
            )}
          </tbody>
        </table>
      </div>
      <StalledRecovery
        rows={groups.flatMap((g) => [g.holder, ...g.children])}
      />
    </Section>
  );
}

function ConnectionsSection({ connections }: { connections: QueueHolder[] }) {
  return (
    <Section title="Connected (no resources held)">
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <Th>Run</Th>
              <Th hideSm>Pipeline</Th>
              <Th hideSm>Repo</Th>
              <Th right>Elapsed</Th>
            </tr>
          </thead>
          <tbody>
            {connections.map((h) => (
              <tr
                key={queueRowID(h)}
                className="border-t border-[var(--border)] bg-[var(--surface)]"
              >
                <Td>
                  <RunCell h={h} />
                </Td>
                <Td hideSm mono muted>
                  {h.pipeline || "-"}
                </Td>
                <Td hideSm mono muted>
                  {h.repo || "-"}
                </Td>
                <Td right mono>
                  {fmtDuration(h.elapsed_ms)}
                </Td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <StalledRecovery rows={connections} />
    </Section>
  );
}

function StalledRecovery({ rows }: { rows: QueueHolder[] }) {
  return (
    <>
      {rows
        .filter((h) => h.stalled && h.recovery)
        .map((h) => (
          <div key={`rec-${queueRowID(h)}`} className="mt-2">
            <Callout tone="danger">
              <span className="font-mono text-violet-300">{h.run_id}</span> is
              stalled (idle while runs wait). Recover with:
              <code className="block mt-1 font-mono text-[var(--foreground)] bg-[var(--background)] rounded px-2 py-1 overflow-x-auto">
                {h.recovery}
              </code>
            </Callout>
          </div>
        ))}
    </>
  );
}

function RunCell({ h, attached }: { h: QueueHolder; attached?: boolean }) {
  // A lease whose parent sits in the other table still rides that lease.
  const rides = attached || !!h.parent;
  return (
    <div className={rides ? "pl-4 flex items-center gap-1.5" : ""}>
      {rides && (
        <span className="text-[var(--muted)] text-xs" aria-hidden="true">
          ↳
        </span>
      )}
      <RunLink id={h.run_id} label={queueRunLabel(h)} />
      {rides && (
        <Tooltip content="Rides its parent's lease; draws no budget of its own">
          <span className="text-[10px] font-mono text-[var(--muted)] cursor-default">
            attached
          </span>
        </Tooltip>
      )}
      {h.stalled && (
        <Tooltip content="Alive but near-zero CPU while runs wait behind it -- a likely wedge">
          <span className="text-[10px] font-mono px-1.5 py-0.5 rounded bg-red-500/15 text-red-400 cursor-default">
            stalled
          </span>
        </Tooltip>
      )}
      {!h.stalled && h.contended && (
        <Tooltip content="Running slower than its measured profile while the host is saturated">
          <span className="text-[10px] font-mono px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-300 cursor-default">
            contended
          </span>
        </Tooltip>
      )}
    </div>
  );
}

function HolderRow({ h, attached }: { h: QueueHolder; attached?: boolean }) {
  return (
    <tr className="border-t border-[var(--border)] bg-[var(--surface)]">
      <Td>
        <RunCell h={h} attached={attached} />
      </Td>
      <Td hideSm mono muted>
        {h.pipeline || "-"}
      </Td>
      <Td hideSm mono muted>
        {h.repo || "-"}
      </Td>
      <Td right mono>
        {fmtDuration(h.elapsed_ms)}
      </Td>
      <Td mono>
        <CostCell
          cost={fmtHolderCost(h)}
          source={h.parent ? "" : h.cost_source}
        />
      </Td>
      <Td mono muted>{fmtLiveUsage(h, "cores")}</Td>
      <Td mono muted>{fmtLiveUsage(h, "memory")}</Td>
      <Td hideSm mono muted>
        {h.semaphores && h.semaphores.length > 0
          ? h.semaphores.join(", ")
          : "-"}
      </Td>
    </tr>
  );
}

function WaitersSection({ waiters }: { waiters: QueueWaiter[] }) {
  return (
    <Section title="Waiting">
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <Th right>#</Th>
              <Th>Run</Th>
              <Th hideSm>Pipeline</Th>
              <Th hideSm>Repo</Th>
              <Th>Cost</Th>
              <Th right>ETA</Th>
              <Th>Waiting on</Th>
              <Th right hideSm>
                Waited
              </Th>
            </tr>
          </thead>
          <tbody>
            {waiters.length === 0 ? (
              <tr>
                <td
                  colSpan={8}
                  className="px-3 py-3 text-[var(--muted)] text-center bg-[var(--surface)]"
                >
                  No one is queued.
                </td>
              </tr>
            ) : (
              waiters.map((w) => (
                <tr
                  key={queueRowID(w)}
                  className="border-t border-[var(--border)] bg-[var(--surface)] align-top"
                >
                  <Td right mono muted>
                    {w.position}
                  </Td>
                  <Td>
                    <RunLink id={w.run_id} label={queueRunLabel(w)} />
                  </Td>
                  <Td hideSm mono muted>
                    {w.pipeline || "-"}
                  </Td>
                  <Td hideSm mono muted>
                    {w.repo || "-"}
                  </Td>
                  <Td mono>
                    <CostCell
                      cost={fmtCost(w.resources)}
                      source={w.cost_source}
                    />
                  </Td>
                  <Td right mono>
                    {fmtETA(w.expected_start_ms)}
                  </Td>
                  <Td>
                    <WaitingOn keys={w.waiting_on} reason={w.blocking_reason} />
                  </Td>
                  <Td right mono muted hideSm>
                    {fmtDuration(w.waiting_ms ?? 0)}
                  </Td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </Section>
  );
}

function WaitingOn({ keys, reason }: { keys?: string[]; reason?: string }) {
  const label =
    keys && keys.length > 0
      ? keys.join(", ")
      : reason
        ? "capacity"
        : "arrival order";
  const body = (
    <span className="font-mono text-xs text-[var(--warning)] cursor-default">
      {label}
    </span>
  );
  if (!reason) return body;
  return <Tooltip content={reason}>{body}</Tooltip>;
}

function CostCell({ cost, source }: { cost: string; source?: string }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      <span>{cost}</span>
      {source && <SourceChip source={source} />}
    </span>
  );
}

function SourceChip({ source }: { source: string }) {
  const hint: Record<string, string> = {
    pin: "Cost fixed by an explicit pin",
    measured: "Cost from the run's measured profile",
    default: "Fallback cost until enough measurements are available",
  };
  return (
    <Tooltip content={hint[source] || `Cost source: ${source}`}>
      <span className="text-[10px] font-mono px-1 py-0.5 rounded bg-[var(--surface-raised)] text-[var(--muted)] cursor-default">
        {source}
      </span>
    </Tooltip>
  );
}

function RunLink({ id, label }: { id: string; label?: string }) {
  return (
    <Link
      href={`/runs?run=${encodeURIComponent(id)}`}
      className="font-mono text-xs text-violet-300 hover:underline"
    >
      {label || id}
    </Link>
  );
}

function queueRunLabel(row: { run_id: string; display_run_id?: string }) {
  return row.display_run_id || row.run_id;
}

function Callout({
  tone,
  children,
}: {
  tone: "warning" | "danger";
  children: React.ReactNode;
}) {
  const cls =
    tone === "danger"
      ? "border-red-500/40 bg-red-500/10 text-red-300"
      : "border-amber-500/40 bg-amber-500/10 text-amber-300";
  return (
    <div className={`text-sm rounded-lg border px-3 py-2 ${cls}`}>
      {children}
    </div>
  );
}

function Th({
  children,
  right,
  hideSm,
}: {
  children: React.ReactNode;
  right?: boolean;
  hideSm?: boolean;
}) {
  return (
    <th
      className={`px-3 py-2 font-bold ${right ? "text-right" : "text-left"} ${
        hideSm ? "hidden sm:table-cell" : ""
      }`}
    >
      {children}
    </th>
  );
}

function Td({
  children,
  right,
  mono,
  muted,
  hideSm,
}: {
  children: React.ReactNode;
  right?: boolean;
  mono?: boolean;
  muted?: boolean;
  hideSm?: boolean;
}) {
  return (
    <td
      className={`px-3 py-2 ${right ? "text-right" : "text-left"} ${
        mono ? "font-mono text-xs" : ""
      } ${muted ? "text-[var(--muted)]" : ""} ${
        hideSm ? "hidden sm:table-cell" : ""
      }`}
    >
      {children}
    </td>
  );
}

function Skeleton() {
  return (
    <div className="flex flex-col gap-4 animate-pulse">
      {[0, 1, 2].map((i) => (
        <div
          key={i}
          className="h-28 rounded-lg border border-[var(--border)] bg-[var(--surface)]"
        />
      ))}
    </div>
  );
}

function EmptyState({ error }: { error?: string }) {
  if (error) {
    return (
      <div className="rounded-lg border border-[var(--border)] bg-[var(--surface)] p-6 text-sm text-[var(--foreground)]">
        {error}
      </div>
    );
  }
  return (
    <div className="rounded-lg border border-[var(--border)] bg-[var(--surface)] p-6 flex items-start gap-3">
      <span className="w-2.5 h-2.5 rounded-full bg-[var(--muted)] shrink-0 mt-1.5" />
      <div>
        <div className="text-sm text-[var(--foreground)]">
          No admission daemon running; nothing is queued.
        </div>
        <div className="text-xs text-[var(--muted)] mt-1">
          The daemon starts automatically with your next run and arbitrates
          local capacity from there.
        </div>
      </div>
    </div>
  );
}
