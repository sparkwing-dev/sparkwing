"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import Link from "next/link";
import {
  type QueueHolder,
  type QueueResource,
  type QueueState,
  type QueueWaiter,
  type SizingDetail,
  type SizingPage,
  type SizingSelection,
  type SizingStep,
  getQueue,
  getSizing,
  getSizingExplanation,
} from "@/lib/api";
import {
  daemonUptimeLabel,
  externalCell,
  externalUnmeasuredNote,
  fmtAmount,
  fmtCost,
  fmtDuration,
  fmtHolderCost,
  groupHolders,
  hasDaemon,
  humanBytes,
  isHostResource,
  queueLifecycleRows,
  queueRowID,
  resourceAvailable,
  trimFloat,
} from "@/lib/queue";
import {
  type CapacitySortKey,
  chargeBasisLabel,
  mismatchNote,
  rankLabel,
  sortSizing,
} from "@/lib/capacity";
import ReadAlert from "@/components/ReadAlert";
import Tooltip from "@/components/Tooltip";
import { showsLocalAdmission } from "@/lib/navTabs";
import { startSerialPolling } from "@/lib/resourceObservability";
import { useTeamState } from "@/lib/useTeam";

const HOST_POLL_MS = 2000;
const PRICING_POLL_MS = 10000;

interface Polled<T> {
  // undefined until the first answer.
  value: T | undefined;
  // Why the latest read failed; value then holds the last answer, if any.
  error: string | null;
  // How many answers have arrived.
  answers: number;
}

// usePolled reads load now and every intervalMS while the tab is visible. The
// caller keeps load's identity stable; a new one starts a new poll.
function usePolled<T>(load: () => Promise<T>, intervalMS: number, enabled = true): Polled<T> {
  const [polled, setPolled] = useState<Polled<T>>({ value: undefined, error: null, answers: 0 });
  useEffect(() => {
    if (!enabled) return;
    return startSerialPolling({
      load,
      publish: (value) =>
        setPolled((last) => ({ value, error: null, answers: last.answers + 1 })),
      fail: (e) =>
        setPolled((last) => ({
          ...last,
          error: `${e instanceof Error ? e.message : String(e)} Retrying automatically.`,
        })),
      intervalMS,
      active: () => !document.hidden,
    });
  }, [load, intervalMS, enabled]);
  return polled;
}

export default function CapacityPage() {
  const team = useTeamState();
  const localAdmission = showsLocalAdmission(team.status);
  const host = usePolled(getQueue, HOST_POLL_MS, localAdmission);
  const pricing = usePolled(getSizing, PRICING_POLL_MS, localAdmission);
  const [selected, setSelected] = useState<string>("");
  const [sortKey, setSortKey] = useState<CapacitySortKey>("charge");
  const [ascending, setAscending] = useState(false);

  const rows = useMemo(
    () => sortSizing(pricing.value?.sizing ?? [], sortKey, ascending),
    [pricing, sortKey, ascending],
  );

  const onSort = useCallback(
    (key: CapacitySortKey) => {
      if (key === sortKey) {
        setAscending((v) => !v);
        return;
      }
      setSortKey(key);
      setAscending(key === "pipeline");
    },
    [sortKey],
  );

  if (!localAdmission) {
    return (
      <div className="flex-1 overflow-y-auto p-6 max-w-6xl mx-auto w-full">
        <h1 className="text-xl font-bold">Capacity is local to a machine</h1>
        <p className="mt-3 text-sm text-[var(--muted)]">
          Runner capacity is in <Link href="/cluster" className="text-[var(--accent)]">Fleet</Link>.
          Run trends are in <Link href="/analytics" className="text-[var(--accent)]">Analytics</Link>.
        </p>
      </div>
    );
  }

  return (
    <div className="flex-1 overflow-y-auto p-6 max-w-6xl mx-auto w-full">
      <Header host={host} />
      <div className="flex flex-col gap-8">
        <HostSection host={host} />
        <PricingSection
          pricing={pricing}
          rows={rows}
          sortKey={sortKey}
          ascending={ascending}
          onSort={onSort}
          selected={selected}
          onSelect={(pipeline) =>
            setSelected((cur) => (cur === pipeline ? "" : pipeline))
          }
        />
        <ExplainSection
          selected={selected}
          hasPricing={(pricing.value?.sizing.length ?? 0) > 0}
        />
      </div>
    </div>
  );
}

function Header({ host }: { host: Polled<QueueState> }) {
  const qs = host.value;
  const failed = host.error !== null;
  const running = !failed && qs !== undefined && hasDaemon(qs);
  const uptime = qs ? daemonUptimeLabel(qs) : "";
  return (
    <div className="mb-5">
      <div className="flex items-baseline justify-between mb-1">
        <div className="flex items-center gap-2">
          <h1 className="text-xl font-bold">Capacity</h1>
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
              key={host.answers}
              className={`inline-block w-2 h-2 rounded-full cursor-default ${
                running
                  ? "bg-[var(--success)] animate-ping-once"
                  : "bg-[var(--muted)]"
              }`}
            />
          </Tooltip>
        </div>
        <span className="text-[10px] font-mono text-[var(--muted)]">
          host every {HOST_POLL_MS / 1000}s · pricing every{" "}
          {PRICING_POLL_MS / 1000}s
        </span>
      </div>
      <div className="text-sm text-[var(--muted)]">
        What admission is charging on this machine and how much capacity is
        available.
      </div>
      {running && (qs?.daemon_version || uptime) ? (
        <div className="text-[11px] font-mono text-[var(--muted)] mt-0.5">
          daemon {qs?.daemon_version || "unknown"}
          {uptime ? `, ${uptime}` : ""}
        </div>
      ) : null}
    </div>
  );
}

const HOST_HINT = "The ledger admission grants against, as the daemon sees it.";

function HostSection({ host: { value: qs, error } }: { host: Polled<QueueState> }) {
  if (error && (!qs || !hasDaemon(qs))) {
    return (
      <Section title="Host, live" hint={HOST_HINT}>
        <ReadAlert>{error}</ReadAlert>
      </Section>
    );
  }
  if (!qs) return <Skeleton title="Host, live" />;
  if (!hasDaemon(qs)) {
    return (
      <Section
        title="Host, live"
        hint={HOST_HINT}
      >
        <Empty>
          <div className="text-sm text-[var(--foreground)]">
            {qs.daemon_error ??
              "Daemon not running; nothing is being admitted or charged."}
          </div>
          <div className="text-xs text-[var(--muted)] mt-1">
            The daemon starts with your next run and arbitrates local capacity
            from there. Learned pricing below is read from the runs store and
            stays available meanwhile.
          </div>
        </Empty>
      </Section>
    );
  }
  const waiters = qs.waiters ?? [];
  const holders = groupHolders(queueLifecycleRows(qs.holders ?? [], waiters));
  const unmeasured = externalUnmeasuredNote(qs);
  const sampleAge = qs.external_sample_age_ms ?? 0;
  return (
    <Section
      title="Host, live"
      hint={HOST_HINT}
    >
      {error && <ReadAlert>{error}</ReadAlert>}
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <Th>Resource</Th>
              <Th right>Capacity</Th>
              <Th right>Held</Th>
              <Th right>Reserved</Th>
              <Th right>External</Th>
              <Th right>Available</Th>
            </tr>
          </thead>
          <tbody>
            {(qs.resources ?? []).length === 0 ? (
              <tr>
                <td
                  colSpan={6}
                  className="px-3 py-3 text-[var(--muted)] text-center bg-[var(--surface)]"
                >
                  No resource dimensions reported.
                </td>
              </tr>
            ) : (
              (qs.resources ?? []).map((r) => {
                const available = resourceAvailable(r);
                return (
                  <tr
                    key={r.key}
                    className="border-t border-[var(--border)] bg-[var(--surface)]"
                  >
                    <Td>
                      <span className="font-mono">{r.key}</span>
                    </Td>
                    <Td right mono>
                      {fmtAmount(r.key, r.capacity)}
                    </Td>
                    <Td right mono>
                      {fmtAmount(r.key, r.held)}
                    </Td>
                    <Td right mono muted>
                      {r.key === "cores" || r.key === "memory"
                        ? fmtAmount(r.key, r.reserved ?? 0)
                        : "-"}
                    </Td>
                    <Td right mono muted>
                      <ExternalCell r={r} />
                    </Td>
                    <Td right mono>
                      <span
                        className={
                          available <= 0
                            ? "text-[var(--warning)]"
                            : "text-[var(--success)]"
                        }
                      >
                        {fmtAmount(r.key, available)}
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
        Capacity, Held, and Available come from the budgeted ledger. Reserved
        and External describe the whole machine. By default, external CPU counts against
        the reserve first.
      </p>
      {sampleAge > 0 && (
        <div className="mt-2 text-[11px] font-mono text-[var(--muted)]">
          external reading {fmtDuration(sampleAge)} old
        </div>
      )}
      {qs.ignore_external && (
        <p className="mt-2 text-[11px] text-[var(--warning)]">
          Admission is configured to ignore external load.
        </p>
      )}
      {unmeasured && (
        <div className="mt-2">
          <Callout tone="warning">{unmeasured}</Callout>
        </div>
      )}

      <SubTitle>Holding now</SubTitle>
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <Th>Run</Th>
              <Th hideSm>Pipeline</Th>
              <Th right>Elapsed</Th>
              <Th>Charged</Th>
              <Th>Why that charge</Th>
            </tr>
          </thead>
          <tbody>
            {holders.length === 0 ? (
              <tr>
                <td
                  colSpan={5}
                  className="px-3 py-3 text-[var(--muted)] text-center bg-[var(--surface)]"
                >
                  Nothing is holding capacity.
                </td>
              </tr>
            ) : (
              holders.flatMap((g) => [
                <HolderRow key={queueRowID(g.holder)} h={g.holder} />,
                ...g.children.map((c) => (
                  <HolderRow key={queueRowID(c)} h={c} attached />
                )),
              ])
            )}
          </tbody>
        </table>
      </div>

      <SubTitle>Waiting</SubTitle>
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <Th right>#</Th>
              <Th>Run</Th>
              <Th hideSm>Pipeline</Th>
              <Th>Needs</Th>
              <Th>Blocked because</Th>
              <Th right hideSm>
                Waited
              </Th>
            </tr>
          </thead>
          <tbody>
            {waiters.length === 0 ? (
              <tr>
                <td
                  colSpan={6}
                  className="px-3 py-3 text-[var(--muted)] text-center bg-[var(--surface)]"
                >
                  No one is queued.
                </td>
              </tr>
            ) : (
              waiters.map((w) => <WaiterRow key={queueRowID(w)} w={w} />)
            )}
          </tbody>
        </table>
      </div>
    </Section>
  );
}

function ExternalCell({ r }: { r: QueueResource }) {
  const label = externalCell(r, fmtAmount);
  if (!isHostResource(r.key)) return <>{label}</>;
  return (
    <Tooltip content={externalSourceTooltip(r.external_source ?? "")}>
      <span className="cursor-default">{label}</span>
    </Tooltip>
  );
}

function externalSourceTooltip(source: string): string {
  switch (source) {
    case "":
      return "This daemon predates the field that says where the figure came from, so whether it was measured is unknown";
    case "unmeasured":
      return "The host sensor did not provide a measurement for this dimension";
    case "measured":
      return "Measured from the host, outside sparkwing";
    case "unattributed":
      return "Recent CPU readings include work whose owner could not be identified";
    default:
      return `Measured from the host, reported as "${source}" -- a provenance this page does not know`;
  }
}

function HolderRow({ h, attached }: { h: QueueHolder; attached?: boolean }) {
  return (
    <tr className="border-t border-[var(--border)] bg-[var(--surface)] align-top">
      <Td>
        <div className={attached ? "pl-4 flex items-center gap-1.5" : ""}>
          {attached && (
            <span className="text-[var(--muted)] text-xs" aria-hidden="true">
              ↳
            </span>
          )}
          <RunLink id={h.run_id} label={h.display_run_id || h.run_id} />
          {h.connection_only && (
            <Tooltip content="Keeps the run connected for lifecycle and finalization; holds no host resource">
              <span>
                <Chip tone="neutral">lifecycle</Chip>
              </span>
            </Tooltip>
          )}
          {h.stalled && <Chip tone="danger">stalled</Chip>}
          {!h.stalled && h.contended && <Chip tone="warning">contended</Chip>}
        </div>
      </Td>
      <Td hideSm mono muted>
        {h.pipeline || "-"}
      </Td>
      <Td right mono>
        {fmtDuration(h.elapsed_ms)}
      </Td>
      <Td mono>{h.connection_only ? "-" : fmtHolderCost(h)}</Td>
      <Td>
        {h.connection_only ? (
          <span className="text-xs text-[var(--muted)]">
            charged nothing; draws no budget
          </span>
        ) : (
          <Rationale source={h.cost_source} rationale={h.cost_rationale} />
        )}
      </Td>
    </tr>
  );
}

function WaiterRow({ w }: { w: QueueWaiter }) {
  return (
    <tr className="border-t border-[var(--border)] bg-[var(--surface)] align-top">
      <Td right mono muted>
        {w.position}
      </Td>
      <Td>
        <RunLink id={w.run_id} label={w.display_run_id || w.run_id} />
      </Td>
      <Td hideSm mono muted>
        {w.pipeline || "-"}
      </Td>
      <Td mono>
        <div>{fmtCost(w.resources)}</div>
        <Rationale source={w.cost_source} rationale={w.cost_rationale} />
      </Td>
      <Td>
        {w.blocking_reason ? (
          <span className="text-xs text-[var(--warning)]">
            {w.blocking_reason}
          </span>
        ) : (
          <span className="text-xs text-[var(--muted)]">
            arrival order behind a heavier request
          </span>
        )}
      </Td>
      <Td right mono muted hideSm>
        {fmtDuration(w.waiting_ms ?? 0)}
      </Td>
    </tr>
  );
}

function Rationale({
  source,
  rationale,
}: {
  source?: string;
  rationale?: string;
}) {
  if (!source && !rationale) {
    return <span className="text-xs text-[var(--muted)]">unrecorded</span>;
  }
  return (
    <span className="text-xs text-[var(--muted)]">
      {rationale || source}
      {rationale && source ? (
        <span className="ml-1.5 font-mono text-[10px] px-1 py-0.5 rounded bg-[var(--surface-raised)]">
          {source}
        </span>
      ) : null}
    </span>
  );
}

function PricingSection({
  pricing: { value: pricing, error },
  rows,
  sortKey,
  ascending,
  onSort,
  selected,
  onSelect,
}: {
  pricing: Polled<SizingPage | null>;
  rows: SizingDetail[];
  sortKey: CapacitySortKey;
  ascending: boolean;
  onSort: (key: CapacitySortKey) => void;
  selected: string;
  onSelect: (pipeline: string) => void;
}) {
  if (error && rows.length === 0) {
    return (
      <Section title="Pipelines, priced">
        <ReadAlert>{error}</ReadAlert>
      </Section>
    );
  }
  if (pricing === undefined) return <Skeleton title="Pipelines, priced" />;
  if (pricing === null) {
    return (
      <Section title="Pipelines, priced">
        <Empty>
          <div className="text-sm text-[var(--foreground)]">
            Learned pricing is unavailable here.
          </div>
          <div className="text-xs text-[var(--muted)] mt-1">
            Profiles live in the local runs store, so this table appears when
            the dashboard is reading one.
          </div>
        </Empty>
      </Section>
    );
  }
  if (rows.length === 0) {
    return (
      <Section title="Pipelines, priced">
        <Empty>
          <div className="text-sm text-[var(--foreground)]">
            Nothing has been measured yet.
          </div>
          <div className="text-xs text-[var(--muted)] mt-1">
            A pipeline is priced after {pricing.constants.min_samples} clean
            runs; until then it is charged the cold-start default of{" "}
            {trimFloat(pricing.constants.cold_start_cores)} cores.
          </div>
        </Empty>
      </Section>
    );
  }
  return (
    <Section
      title="Pipelines, priced"
      hint={`What ${rows.length} measured pipeline${rows.length === 1 ? "" : "s"} would be charged on this ${pricing.machine_cores}-core machine. Click a row for its derivation.`}
    >
      {error && <ReadAlert>{error}</ReadAlert>}
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <SortTh
                label="Pipeline"
                col="pipeline"
                sortKey={sortKey}
                ascending={ascending}
                onSort={onSort}
              />
              <SortTh
                label="CPU charge"
                col="charge"
                right
                sortKey={sortKey}
                ascending={ascending}
                onSort={onSort}
              />
              <Th>From</Th>
              <SortTh
                label="Mem charge"
                col="memory"
                right
                sortKey={sortKey}
                ascending={ascending}
                onSort={onSort}
              />
              <Th right hideSm>
                Peak / sustained
              </Th>
              <SortTh
                label="Samples"
                col="samples"
                right
                sortKey={sortKey}
                ascending={ascending}
                onSort={onSort}
              />
              <SortTh
                label="p50 / p99"
                col="duration"
                right
                sortKey={sortKey}
                ascending={ascending}
                onSort={onSort}
              />
            </tr>
          </thead>
          <tbody>
            {rows.map((p) => (
              <tr
                key={p.pipeline}
                onClick={() => onSelect(p.pipeline)}
                className={`border-t border-[var(--border)] cursor-pointer hover:bg-[var(--surface-raised)] ${
                  selected === p.pipeline
                    ? "bg-[var(--surface-raised)]"
                    : "bg-[var(--surface)]"
                }`}
              >
                <Td>
                  <span className="font-mono text-xs">
                    {p.pipeline}
                  </span>
                </Td>
                <Td right mono>
                  {trimFloat(p.charge.cores)}
                </Td>
                <Td mono muted>
                  <Tooltip content={p.charge.rationale || p.charge.source}>
                    <span className="cursor-default text-[11px]">
                      {chargeBasisLabel(p.charge.cores_basis)}
                      {p.charge.floor_applied ? " (floored)" : ""}
                    </span>
                  </Tooltip>
                </Td>
                <Td right mono>
                  {p.charge.memory_bytes > 0
                    ? humanBytes(p.charge.memory_bytes)
                    : "-"}
                </Td>
                <Td right mono muted hideSm>
                  {p.rollup
                    ? `${trimFloat(p.rollup.peak_cores)} / ${trimFloat(p.rollup.sustained_cores)}`
                    : "-"}
                </Td>
                <Td right mono muted>
                  {p.rollup?.sample_count ?? "-"}
                </Td>
                <Td right mono muted>
                  {p.rollup
                    ? `${fmtDuration(p.rollup.p50_duration_ns / 1e6)} / ${fmtDuration(p.rollup.p99_duration_ns / 1e6)}`
                    : "-"}
                </Td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Section>
  );
}

function ExplainSection({
  selected,
  hasPricing,
}: {
  selected: string;
  hasPricing: boolean;
}) {
  if (!selected) {
    if (!hasPricing) return null;
    return (
      <Section title="Show the work">
        <Empty>
          <div className="text-sm text-[var(--foreground)]">
            Pick a pipeline above.
          </div>
          <div className="text-xs text-[var(--muted)] mt-1">
            Its sample window appears here with the run each charge was ranked
            out of marked, so the price can be checked by hand.
          </div>
        </Empty>
      </Section>
    );
  }
  return <Explanation key={selected} pipeline={selected} />;
}

function Explanation({ pipeline }: { pipeline: string }) {
  const load = useCallback(() => getSizingExplanation(pipeline), [pipeline]);
  const { value: explain, error } = usePolled(load, PRICING_POLL_MS);
  if (error && !explain) {
    return (
      <Section title="Show the work">
        <ReadAlert>{error}</ReadAlert>
      </Section>
    );
  }
  if (explain === undefined) return <Skeleton title="Show the work" />;
  if (explain === null) {
    return (
      <Section title="Show the work">
        <Empty>
          <div className="text-sm text-[var(--foreground)]">
            {pipeline} has no measured runs left to explain.
          </div>
        </Empty>
      </Section>
    );
  }

  const sel = explain.selections;
  const notes = [
    mismatchNote(sel.cores, "core charge"),
    mismatchNote(sel.memory, "memory charge"),
  ].filter(Boolean);

  return (
    <Section
      title="Show the work"
      hint={`How ${explain.sizing.pipeline} is priced, from the ${explain.samples.length} runs still in its window.`}
    >
      {error && <ReadAlert>{error}</ReadAlert>}
      <ChainList chain={explain.chain} />
      <div className="mt-2 text-[11px] text-[var(--muted)]">
        {explain.ceiling_note}
      </div>

      <SubTitle>Sample window</SubTitle>
      <div className="text-[11px] text-[var(--muted)] mb-2">
        Oldest run first. Cores are charged at {rankLabel(sel.cores)} of each
        run&apos;s sustained draw (itself the p
        {Math.round(explain.constants.sustained_percentile * 100)} of that
        run&apos;s readings, never below its mean); memory at{" "}
        {rankLabel(sel.memory)} of the per-run peaks.
      </div>
      <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
              <Th right>Run</Th>
              <Th right>Duration</Th>
              <Th right>Peak cores</Th>
              <Th right>Sustained cores</Th>
              <Th right>Peak memory</Th>
              <Th>Selected</Th>
            </tr>
          </thead>
          <tbody>
            {explain.samples.length === 0 ? (
              <tr>
                <td
                  colSpan={6}
                  className="px-3 py-3 text-[var(--muted)] text-center bg-[var(--surface)]"
                >
                  No stored samples; this pipeline is priced without
                  measurement.
                </td>
              </tr>
            ) : (
              explain.samples.map((s) => {
                const marks = [
                  sel.cores.index === s.index ? "cores" : "",
                  sel.memory.index === s.index ? "memory" : "",
                  sel.duration_p50.index === s.index ? "p50" : "",
                  sel.duration_p99.index === s.index ? "p99" : "",
                ].filter(Boolean);
                const chargeMark =
                  sel.cores.index === s.index || sel.memory.index === s.index;
                return (
                  <tr
                    key={s.index}
                    className={`border-t border-[var(--border)] ${
                      chargeMark
                        ? "bg-[var(--surface-raised)]"
                        : "bg-[var(--surface)]"
                    }`}
                  >
                    <Td right mono muted>
                      {s.index + 1}
                    </Td>
                    <Td right mono muted>
                      {fmtDuration(s.duration_ns / 1e6)}
                    </Td>
                    <Td right mono muted>
                      {trimFloat(s.peak_cores)}
                    </Td>
                    <Td right mono>
                      <span
                        className={
                          sel.cores.index === s.index
                            ? "text-[var(--success)] font-bold"
                            : ""
                        }
                      >
                        {trimFloat(s.sustained_cores)}
                      </span>
                    </Td>
                    <Td right mono>
                      <span
                        className={
                          sel.memory.index === s.index
                            ? "text-[var(--success)] font-bold"
                            : ""
                        }
                      >
                        {humanBytes(s.peak_memory_bytes)}
                      </span>
                    </Td>
                    <Td>
                      <div className="flex flex-wrap gap-1">
                        {marks.map((m) => (
                          <Chip
                            key={m}
                            tone={
                              m === "cores" || m === "memory"
                                ? "success"
                                : "neutral"
                            }
                          >
                            {m}
                          </Chip>
                        ))}
                      </div>
                    </Td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>
      <div className="mt-2 flex flex-col gap-1 text-[11px] font-mono text-[var(--muted)]">
        <SelectionLine label="cores" sel={sel.cores} unit="cores" />
        <SelectionLine label="memory" sel={sel.memory} unit="bytes" />
      </div>
      {notes.map((n) => (
        <div key={n} className="mt-2">
          <Callout tone="danger">{n}</Callout>
        </div>
      ))}

      {explain.sizing.jobs.length > 0 && (
        <>
          <SubTitle>Nodes measured under this pipeline</SubTitle>
          <div className="overflow-x-auto rounded-lg border border-[var(--border)]">
            <table className="w-full text-sm">
              <thead>
                <tr className="text-[10px] uppercase tracking-wider text-[var(--muted)] bg-[var(--surface)]">
                  <Th>Node</Th>
                  <Th right>Samples</Th>
                  <Th right>Peak cores</Th>
                  <Th right>Sustained</Th>
                  <Th right>Peak memory</Th>
                  <Th right>p50 / p99</Th>
                </tr>
              </thead>
              <tbody>
                {explain.sizing.jobs.map((n) => (
                  <tr
                    key={n.job_id}
                    className="border-t border-[var(--border)] bg-[var(--surface)]"
                  >
                    <Td mono>{n.job_id}</Td>
                    <Td right mono muted>
                      {n.sample_count}
                    </Td>
                    <Td right mono muted>
                      {trimFloat(n.peak_cores)}
                    </Td>
                    <Td right mono muted>
                      {trimFloat(n.sustained_cores)}
                    </Td>
                    <Td right mono muted>
                      {humanBytes(n.peak_memory_bytes)}
                    </Td>
                    <Td right mono muted>
                      {fmtDuration(n.p50_duration_ns / 1e6)} /{" "}
                      {fmtDuration(n.p99_duration_ns / 1e6)}
                    </Td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </Section>
  );
}

function SelectionLine({
  label,
  sel,
  unit,
}: {
  label: string;
  sel: SizingSelection;
  unit: string;
}) {
  if (sel.unmeasured || sel.count === 0) {
    return <div>{label}: no samples to rank</div>;
  }
  const value = unit === "bytes" ? humanBytes(sel.value) : trimFloat(sel.value);
  return (
    <div>
      {label}: {rankLabel(sel)} → run {sel.index + 1} → {value}
      {sel.matches ? "" : " (does not match the stored charge)"}
    </div>
  );
}

function ChainList({ chain }: { chain: SizingStep[] }) {
  return (
    <ol className="flex flex-col gap-1.5">
      {chain.map((step) => (
        <li
          key={step.step}
          className={`rounded-lg border px-3 py-2 text-sm ${
            step.applied
              ? "border-[var(--accent)] bg-[var(--surface-raised)]"
              : "border-[var(--border)] bg-[var(--surface)] opacity-70"
          }`}
        >
          <div className="flex items-baseline justify-between gap-3">
            <span className="flex items-center gap-2">
              <span className="font-medium">{step.label}</span>
              {step.applied ? (
                <Chip tone="success">charged</Chip>
              ) : step.eligible ? (
                <Chip tone="neutral">available</Chip>
              ) : (
                <Chip tone="neutral">n/a</Chip>
              )}
            </span>
            <span className="font-mono text-xs whitespace-nowrap">
              {step.cores > 0 || step.eligible
                ? `${trimFloat(step.cores)} cores`
                : "-"}
              {step.memory_bytes > 0
                ? `, ${humanBytes(step.memory_bytes)}`
                : ""}
            </span>
          </div>
          {step.detail && (
            <div className="text-[11px] text-[var(--muted)] mt-0.5">
              {step.detail}
            </div>
          )}
        </li>
      ))}
    </ol>
  );
}

function Section({
  title,
  hint,
  children,
}: {
  title: string;
  hint?: string;
  children: React.ReactNode;
}) {
  return (
    <div>
      <h2 className="text-xs font-bold uppercase tracking-wider text-[var(--muted)] mb-1">
        {title}
      </h2>
      {hint && <div className="text-xs text-[var(--muted)] mb-2">{hint}</div>}
      {children}
    </div>
  );
}

function SubTitle({ children }: { children: React.ReactNode }) {
  return (
    <h3 className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)] mt-4 mb-2">
      {children}
    </h3>
  );
}

function Empty({ children }: { children: React.ReactNode }) {
  return (
    <div className="rounded-lg border border-[var(--border)] bg-[var(--surface)] p-6 flex items-start gap-3">
      <span className="w-2.5 h-2.5 rounded-full bg-[var(--muted)] shrink-0 mt-1.5" />
      <div>{children}</div>
    </div>
  );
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

function Chip({
  tone,
  children,
}: {
  tone: "success" | "warning" | "danger" | "neutral";
  children: React.ReactNode;
}) {
  const cls = {
    success: "bg-green-500/15 text-green-400",
    warning: "bg-amber-500/15 text-amber-300",
    danger: "bg-red-500/15 text-red-400",
    neutral: "bg-[var(--surface-raised)] text-[var(--muted)]",
  }[tone];
  return (
    <span
      className={`text-[10px] font-mono px-1.5 py-0.5 rounded cursor-default ${cls}`}
    >
      {children}
    </span>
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

function SortTh({
  label,
  col,
  right,
  sortKey,
  ascending,
  onSort,
}: {
  label: string;
  col: CapacitySortKey;
  right?: boolean;
  sortKey: CapacitySortKey;
  ascending: boolean;
  onSort: (key: CapacitySortKey) => void;
}) {
  const active = sortKey === col;
  return (
    <th
      className={`px-3 py-2 font-bold ${right ? "text-right" : "text-left"}`}
      aria-sort={active ? (ascending ? "ascending" : "descending") : "none"}
    >
      <button
        type="button"
        onClick={() => onSort(col)}
        className={`uppercase tracking-wider hover:text-[var(--foreground)] ${
          active ? "text-[var(--foreground)]" : ""
        }`}
      >
        {label}
        {active ? (ascending ? " ↑" : " ↓") : ""}
      </button>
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

function Skeleton({ title }: { title: string }) {
  return (
    <Section title={title}>
      <div className="flex flex-col gap-4 animate-pulse">
        {[0, 1].map((i) => (
          <div
            key={i}
            className="h-24 rounded-lg border border-[var(--border)] bg-[var(--surface)]"
          />
        ))}
      </div>
    </Section>
  );
}
