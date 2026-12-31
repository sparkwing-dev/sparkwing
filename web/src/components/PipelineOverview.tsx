"use client";


import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useRouter, useSearchParams } from "next/navigation";
import {
  type PipelineMeta,
  type Run,
  getPipelines,
  getRuns,
  runDurationMs,
} from "@/lib/api";
import { hasTimestamp, runElapsedMs, runStartedAt, runTimestamp } from "@/lib/runTime";
import TriggerForm from "@/components/TriggerForm";
import ReadAlert from "@/components/ReadAlert";
import Tooltip from "@/components/Tooltip";
import {
  type FilterCtx,
  FilterableValue,
  FullFilterBar,
  activeFilterCount,
  buildGroupsFromState,
  clearAllFilters,
  computeOptions,
  runMatchesFilter,
  useFilterCtx,
  useFilterDropdownState,
  useUrlFilterState,
} from "@/components/RunFilters";
import {
  fmtAgo,
  fmtClock,
  fmtDatePrefix,
  fmtFullDate,
  fmtMs,
} from "@/lib/timeFormat";
import { useCurrentTime } from "@/lib/useCurrentTime";
import { deferOnce, scheduleMicrotask } from "@/lib/deferredOnce";

const POLL_MS = 5000;
const RUNS_WINDOW = 200;
const SPARK_SIZE = 30;

interface PipelineRow {
  key: string;
  pipeline: string;
  repo: string | null;
  meta: PipelineMeta | null;
  runs: Run[];
  lastRun: Run | null;
  stats: { total: number; passed: number; failed: number; running: number };
  avgDurMs: number;
}

function repoLabel(r: Run): string | null {
  const raw = r.repo || r.github_repo;
  if (!raw) return null;
  const slash = raw.lastIndexOf("/");
  return slash >= 0 ? raw.slice(slash + 1) : raw;
}

function buildRows(
  registry: Record<string, PipelineMeta>,
  loadedRuns: Run[],
  matches: (run: Run) => boolean,
): PipelineRow[] {
  const runs = loadedRuns.filter(matches);
  const runsByKey = new Map<
    string,
    { pipeline: string; repo: string | null; runs: Run[] }
  >();
  for (const r of runs) {
    const repo = repoLabel(r);
    const key = repo ? `${repo}/${r.pipeline}` : r.pipeline;
    const bucket = runsByKey.get(key);
    if (bucket) bucket.runs.push(r);
    else runsByKey.set(key, { pipeline: r.pipeline, repo, runs: [r] });
  }

  const out: PipelineRow[] = [];
  for (const [key, { pipeline, repo, runs: pipelineRuns }] of runsByKey) {
    const passed = pipelineRuns.filter((r) => r.status === "success").length;
    const failed = pipelineRuns.filter((r) => r.status === "failed").length;
    const running = pipelineRuns.filter((r) => r.status === "running").length;
    const finished = pipelineRuns.filter(
      (r) => r.finished_at && runDurationMs(r) > 0,
    );
    const avgDurMs = finished.length
      ? finished.reduce((a, r) => a + runDurationMs(r), 0) / finished.length
      : 0;
    out.push({
      key,
      pipeline,
      repo,
      meta: registry[pipeline] || null,
      runs: pipelineRuns,
      lastRun: pipelineRuns[0] || null,
      stats: { total: pipelineRuns.length, passed, failed, running },
      avgDurMs,
    });
  }

  const loadedPipelines = new Set(loadedRuns.map((r) => r.pipeline));
  for (const [name, meta] of Object.entries(registry)) {
    if (loadedPipelines.has(name)) continue;
    const latest = { id: "", pipeline: name, status: meta.last_status ?? "", started_at: meta.last_run_at ?? "" };
    if (!matches(latest)) continue;
    out.push({
      key: name,
      pipeline: name,
      repo: null,
      meta,
      runs: [],
      lastRun: null,
      stats: { total: 0, passed: 0, failed: 0, running: 0 },
      avgDurMs: 0,
    });
  }

  return out;
}

function sortRows(a: PipelineRow, b: PipelineRow): number {
  const at = a.lastRun ? Date.parse(runTimestamp(a.lastRun) ?? "") || 0 : 0;
  const bt = b.lastRun ? Date.parse(runTimestamp(b.lastRun) ?? "") || 0 : 0;
  if (at !== bt) return bt - at;
  return a.key.localeCompare(b.key);
}

export default function PipelineOverview({
  pivotTabs,
}: {
  pivotTabs?: React.ReactNode;
} = {}) {
  const [registry, setRegistry] = useState<Record<string, PipelineMeta> | null>(null);
  const [runs, setRuns] = useState<Run[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [triggerOpen, setTriggerOpen] = useState<string | null>(null);
  const filterState = useUrlFilterState();
  const filterCtx = useFilterCtx(filterState);
  const { openDropdown, setOpenDropdown, filterRef } = useFilterDropdownState();
  const searchParams = useSearchParams();
  const router = useRouter();
  const selectedRun = searchParams.get("run");
  const expandedFromUrl = useMemo(() => {
    const raw = searchParams.get("exp");
    if (!raw) return new Set<string>();
    return new Set(raw.split(",").filter(Boolean));
  }, [searchParams]);
  const [expanded, setExpanded] = useState<Set<string>>(expandedFromUrl);
  const lastWrittenExpRef = useRef<string>(
    [...expandedFromUrl].sort().join(","),
  );
  useEffect(() => {
    const next = [...expanded].sort().join(",");
    if (next === lastWrittenExpRef.current) return;
    lastWrittenExpRef.current = next;
    const params = new URLSearchParams(searchParams.toString());
    if (next) params.set("exp", next);
    else params.delete("exp");
    const qs = params.toString();
    router.replace(qs ? `/runs?${qs}` : "/runs", { scroll: false });
  }, [expanded, searchParams, router]);
  const openRunInActivity = useCallback(
    (id: string) => {
      const params = new URLSearchParams(searchParams.toString());
      params.delete("view");
      params.set("run", id);
      const qs = params.toString();
      router.push(qs ? `/runs?${qs}` : "/runs", { scroll: false });
    },
    [router, searchParams],
  );

  const toggleRunHighlight = useCallback(
    (id: string) => {
      const params = new URLSearchParams(searchParams.toString());
      if (params.get("run") === id) params.delete("run");
      else params.set("run", id);
      const qs = params.toString();
      router.replace(qs ? `/runs?${qs}` : "/runs", { scroll: false });
    },
    [router, searchParams],
  );

  const refresh = useCallback(async () => {
    // Either list is worth showing without the other, so one failure keeps the rest.
    const [reg, rs] = await Promise.allSettled([
      getPipelines(),
      getRuns({ limit: RUNS_WINDOW }),
    ]);
    if (reg.status === "fulfilled") setRegistry(reg.value);
    if (rs.status === "fulfilled") {
      setRuns(rs.value);
      setLoaded(true);
    }
    const failed = [rs, reg].find((read) => read.status === "rejected");
    setLoadError(
      failed
        ? `${failed.reason instanceof Error ? failed.reason.message : String(failed.reason)} Retrying automatically.`
        : null,
    );
  }, []);

  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void refresh();
    });
    const i = window.setInterval(() => {
      if (!document.hidden) refresh();
    }, POLL_MS);
    return () => {
      cancelled = true;
      window.clearInterval(i);
    };
  }, [refresh]);

  const rows = useMemo(
    () => buildRows(registry ?? {}, runs, (r) => runMatchesFilter(r, filterState)).sort(sortRows),
    [registry, runs, filterState],
  );

  const autoExpandedForRef = useRef<string | null>(null);
  useEffect(() => {
    if (!selectedRun) {
      autoExpandedForRef.current = null;
      return;
    }
    const row = rows.find((r) => r.runs.some((rr) => rr.id === selectedRun));
    if (!row) return;
    return deferOnce(
      autoExpandedForRef,
      selectedRun,
      scheduleMicrotask,
      () => {
        setExpanded((cur) => {
          if (cur.has(row.key)) return cur;
          const next = new Set(cur);
          next.add(row.key);
          return next;
        });
        return true;
      },
    );
  }, [selectedRun, rows]);

  const scrolledForRef = useRef<string | null>(null);
  useEffect(() => {
    if (!selectedRun) return;
    if (scrolledForRef.current === selectedRun) return;
    const el = document.querySelector(
      `[data-run-id="${selectedRun}"]`,
    ) as HTMLElement | null;
    if (!el) return;
    scrolledForRef.current = selectedRun;
    el.scrollIntoView({ block: "center", behavior: "smooth" });
  }, [selectedRun, expanded, rows]);

  const options = useMemo(
    () => computeOptions(runs),
    [runs],
  );
  const groups = buildGroupsFromState(filterState, options);
  const dateGroup = {
    startedAfter: filterState.startedAfter,
    startedBefore: filterState.startedBefore,
    finishedAfter: filterState.finishedAfter,
    finishedBefore: filterState.finishedBefore,
    setStartedAfter: filterState.setStartedAfter,
    setStartedBefore: filterState.setStartedBefore,
    setFinishedAfter: filterState.setFinishedAfter,
    setFinishedBefore: filterState.setFinishedBefore,
  };

  const filtered = rows;

  const totals = useMemo(() => {
    let passed = 0;
    let failed = 0;
    let running = 0;
    for (const r of rows) {
      passed += r.stats.passed;
      failed += r.stats.failed;
      running += r.stats.running;
    }
    return {
      pipelines: rows.length,
      registered: registry && Object.keys(registry).length,
      runs: runs.length,
      passed,
      failed,
      running,
    };
  }, [rows, registry, runs]);

  return (
    <div className="flex flex-col flex-1 overflow-hidden">
      <div
        ref={filterRef}
        className="border-b border-[var(--border)] flex items-center bg-[var(--surface)] shrink-0"
      >
        {pivotTabs}
        <FullFilterBar
          openDropdown={openDropdown}
          setOpenDropdown={setOpenDropdown}
          groups={groups}
          dateGroup={dateGroup}
          searchText={filterState.filterText}
          setSearchText={filterState.setFilterText}
          onClearAll={() => clearAllFilters(filterState)}
        />
      </div>

      <div className="flex-1 overflow-y-auto p-6 w-full">
        <div className="flex items-baseline justify-between mb-4">
          <h1 className="text-xl font-bold">Pipelines</h1>
          <span className="text-[10px] font-mono text-[var(--muted)]">
            /api/v1/pipelines + /api/runs - refresh every {POLL_MS / 1000}s
          </span>
        </div>

        <SummaryCards totals={totals} loaded={loaded} />

        {loadError && (
          <ReadAlert>{loadError}</ReadAlert>
        )}
        {!loaded ? (
          <Panel>Loading pipelines...</Panel>
        ) : filtered.length === 0 ? (
          <EmptyPanel
            hasFilter={activeFilterCount(filterState) > 0}
            registered={totals.registered}
          />
        ) : (
          <div className="space-y-2">
            {filtered.map((row) => (
              <PipelineCard
                key={row.key}
                row={row}
                expanded={expanded.has(row.key)}
                onToggle={() =>
                  setExpanded((cur) => {
                    const next = new Set(cur);
                    if (next.has(row.key)) next.delete(row.key);
                    else next.add(row.key);
                    return next;
                  })
                }
                triggerOpen={triggerOpen === row.key}
                onTrigger={() =>
                  setTriggerOpen((cur) => (cur === row.key ? null : row.key))
                }
                onTriggered={() => {
                  setTriggerOpen(null);
                  refresh();
                }}
                selectedRun={selectedRun}
                onSelectRun={openRunInActivity}
                onHighlightRun={toggleRunHighlight}
                ctx={filterCtx}
              />
            ))}
          </div>
        )}

        <Footer />
      </div>
    </div>
  );
}

function SummaryCards({
  totals,
  loaded,
}: {
  loaded: boolean;
  totals: {
    pipelines: number;
    registered: number | null;
    runs: number;
    passed: number;
    failed: number;
    running: number;
  };
}) {
  const cards = [
    {
      label: "pipelines",
      value: totals.pipelines,
      tip: "Pipelines that match the current filters",
    },
    {
      label: "registered",
      value: totals.registered,
      tip: "Pipelines declared in pipelines.yaml",
    },
    {
      label: `runs (last ${RUNS_WINDOW})`,
      value: totals.runs,
      tip: `Most recent ${RUNS_WINDOW} runs are loaded; filters apply within that window`,
    },
    {
      label: "passed",
      value: totals.passed,
      tip: "Runs that finished successfully",
    },
    {
      label: "failed",
      value: totals.failed,
      tip: "Runs that finished with a failure or cancellation",
    },
    {
      label: "running",
      value: totals.running,
      tip: "Runs currently in flight",
    },
  ];
  return (
    <div className="grid grid-cols-2 md:grid-cols-3 lg:grid-cols-6 gap-3 mb-4">
      {cards.map((c) => (
        <Tooltip key={c.label} content={c.tip}>
          <div className="bg-[var(--surface)] border border-[var(--border)] rounded-lg px-3 py-2 cursor-help">
            <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)]">
              {c.label}
            </div>
            <div className="text-lg font-mono mt-0.5">{loaded ? (c.value ?? "-") : "-"}</div>
          </div>
        </Tooltip>
      ))}
    </div>
  );
}

function PipelineCard({
  row,
  expanded,
  onToggle,
  triggerOpen,
  onTrigger,
  onTriggered,
  selectedRun,
  onSelectRun,
  onHighlightRun,
  ctx,
}: {
  row: PipelineRow;
  expanded: boolean;
  onToggle: () => void;
  triggerOpen: boolean;
  onTrigger: () => void;
  onTriggered: () => void;
  selectedRun: string | null;
  onSelectRun: (id: string) => void;
  onHighlightRun: (id: string) => void;
  ctx: FilterCtx;
}) {
  const { stats } = row;
  const successRate =
    stats.total === 0
      ? null
      : Math.round((stats.passed / Math.max(1, stats.total)) * 100);
  const recent = row.runs.slice(0, SPARK_SIZE);
  const lastTimestamp = row.lastRun ? runTimestamp(row.lastRun) : row.meta?.last_run_at;
  const lastRunTip = row.lastRun
    ? runStartedAt(row.lastRun)
      ? `Last run ${fmtFullDate(row.lastRun.started_at)}`
      : `Not started${lastTimestamp ? ` · queued ${fmtFullDate(lastTimestamp)}` : ""}`
    : lastTimestamp
      ? `Last run ${fmtFullDate(lastTimestamp)}, before the loaded runs`
      : "No runs yet in window";

  return (
    <div className="bg-[var(--surface)] border border-[var(--border)] rounded-lg overflow-hidden">
      <button
        onClick={onToggle}
        className="w-full flex items-center gap-3 px-3 py-2.5 text-left hover:bg-[var(--surface-raised,var(--background))] transition-colors"
      >
        <span className="w-4 text-center text-xs text-[var(--muted)]">
          {expanded ? "-" : "+"}
        </span>
        <span className="font-mono text-sm font-medium truncate flex-1 min-w-0">
          {row.repo && (
            <>
              <FilterableValue
                facet="repo"
                value={row.repo}
                ctx={ctx}
                tooltip={`Repo: ${row.repo}`}
              >
                <span className="text-cyan-400/80">{row.repo}</span>
              </FilterableValue>
              <span className="text-[var(--muted)] mx-1">/</span>
            </>
          )}
          <FilterableValue
            facet="pipeline"
            value={row.pipeline}
            ctx={ctx}
            tooltip={`Pipeline: ${row.pipeline}`}
          >
            <span className="text-violet-300">{row.pipeline}</span>
          </FilterableValue>
        </span>
        <Sparkline runs={recent} />
        <Tooltip
          content={
            successRate === null
              ? "No completed runs in window"
              : `${stats.passed} passed out of ${stats.total} runs`
          }
        >
          <span className="text-xs text-[var(--muted)] font-mono w-20 text-right inline-block">
            {successRate === null ? "-" : `${successRate}%`}
          </span>
        </Tooltip>
        <Tooltip
          content={`${stats.total} total · ${stats.passed} passed · ${stats.failed} failed · ${stats.running} running`}
        >
          <span className="text-xs text-[var(--muted)] font-mono w-24 text-right inline-block">
            {stats.total} run{stats.total === 1 ? "" : "s"}
          </span>
        </Tooltip>
        <Tooltip content={lastRunTip}>
          <span className="text-xs text-[var(--muted)] font-mono w-24 text-right inline-block">
            {row.lastRun || lastTimestamp ? (
              <TimeAgo ts={lastTimestamp ?? ""} />
            ) : (
              "never run"
            )}
          </span>
        </Tooltip>
      </button>

      {row.lastRun?.status === "failed" && row.lastRun.error && (
        <div className="px-3 pb-2 font-mono text-[11px] text-red-400 truncate" title={row.lastRun.error}>
          Latest error: {row.lastRun.error}
        </div>
      )}

      {expanded && (
        <div className="border-t border-[var(--border)] px-3 py-3 space-y-3 text-xs">
          <div className="grid grid-cols-2 md:grid-cols-4 gap-3">
            <KV
              label="passed"
              value={stats.passed}
              tip="Runs that finished successfully"
            />
            <KV
              label="failed"
              value={stats.failed}
              tip="Runs that finished with failure or cancellation"
            />
            <KV
              label="running"
              value={stats.running}
              tip="Runs currently in flight"
            />
            <KV
              label="avg duration"
              value={row.avgDurMs ? formatDuration(row.avgDurMs) : "-"}
              tip="Average duration across completed runs in window"
            />
          </div>

          <div className="flex items-center gap-2">
            <button
              onClick={onTrigger}
              className="text-xs bg-green-500/20 text-green-400 border border-green-500/30 rounded px-2 py-1 font-medium hover:bg-green-500/30"
            >
              {triggerOpen ? "close" : "+ Run this pipeline"}
            </button>
          </div>

          {triggerOpen && (
            <TriggerForm
              pipeline={row.pipeline}
              onTriggered={onTriggered}
              onClose={() => onTrigger()}
            />
          )}

          <RecentRuns
            runs={row.runs.slice(0, 15)}
            selectedRun={selectedRun}
            onSelectRun={onSelectRun}
            onHighlightRun={onHighlightRun}
            ctx={ctx}
          />
        </div>
      )}
    </div>
  );
}

export function Sparkline({ runs }: { runs: Run[] }) {
  const ordered = [...runs].reverse();
  const filler = Math.max(0, SPARK_SIZE - ordered.length);
  return (
    <div className="flex items-center gap-0.5">
      {Array.from({ length: filler }).map((_, i) => (
        <span
          key={`f${i}`}
          className="block w-1.5 h-3 rounded-sm bg-[var(--border)]"
        />
      ))}
      {ordered.map((r) => (
        <Tooltip key={r.id} content={<RunSummaryTip run={r} />}>
          <span
            className={`inline-block align-middle w-1.5 h-3 rounded-sm ${sparkColor(r.status)}`}
          />
        </Tooltip>
      ))}
    </div>
  );
}

function RunSummaryTip({ run }: { run: Run }) {
  const dur = runDurationMs(run);
  return (
    <div className="flex flex-col gap-0.5 font-mono">
      <div className="text-[var(--foreground)]">{run.id}</div>
      <div>
        <span className="text-[var(--muted)]">status </span>
        <span>{run.status}</span>
      </div>
      <div>
        <span className="text-[var(--muted)]">started </span>
        <span>{runStartedAt(run) ? fmtFullDate(run.started_at) : "Not started"}</span>
      </div>
      {run.error && (
        <div className="max-w-xs break-words text-red-300">{run.error}</div>
      )}
      {hasTimestamp(run.finished_at) && (
        <div>
          <span className="text-[var(--muted)]">finished </span>
          <span>{fmtFullDate(run.finished_at)}</span>
        </div>
      )}
      {dur > 0 && (
        <div>
          <span className="text-[var(--muted)]">duration </span>
          <span>{fmtMs(dur)}</span>
        </div>
      )}
      <div>
        <span className="text-[var(--muted)]">{runTimestamp(run) ? fmtAgo(runTimestamp(run)!) : "Not started"}</span>
      </div>
    </div>
  );
}

function sparkColor(status: string): string {
  switch (status) {
    case "success":
      return "bg-green-400";
    case "failed":
      return "bg-red-400";
    case "running":
      return "bg-indigo-400 animate-pulse";
    case "cancelled":
      return "bg-amber-400";
    default:
      return "bg-slate-500";
  }
}

function RecentRuns({
  runs,
  selectedRun,
  onSelectRun,
  onHighlightRun,
  ctx,
}: {
  runs: Run[];
  selectedRun: string | null;
  onSelectRun: (id: string) => void;
  onHighlightRun: (id: string) => void;
  ctx: FilterCtx;
}) {
  if (runs.length === 0) {
    return (
      <div className="text-[var(--muted)]">
        No runs yet for this pipeline in the current window.
      </div>
    );
  }
  return (
    <div>
      <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)] mb-1">
        recent runs
      </div>
      <ul className="divide-y divide-[var(--border)] border border-[var(--border)] rounded">
        {runs.map((r) => {
          const isSelected = selectedRun === r.id;
          return (
            <li
              key={r.id}
              data-run-id={r.id}
              onClick={() => onHighlightRun(r.id)}
              className={`px-2 py-1.5 grid items-center gap-x-1 gap-y-0 grid-cols-[0.5rem_11.5rem_3.5rem_9rem_minmax(0,1fr)_4.5rem_auto] cursor-pointer hover:bg-[var(--surface-raised)] transition-colors ${
                isSelected
                  ? "bg-violet-500/15 border-l-4 border-l-violet-400"
                  : "border-l-4 border-l-transparent"
              }`}
            >
              <FilterableValue
                facet="status"
                value={r.status}
                ctx={ctx}
                tooltip={<RunSummaryTip run={r} />}
              >
                <span
                  className={`inline-block align-middle w-1.5 h-1.5 rounded-full ${sparkColor(r.status)}`}
                />
              </FilterableValue>
              <Tooltip content={`Run: ${r.id}`}>
                <button
                  onClick={(e) => {
                    e.stopPropagation();
                    onSelectRun(r.id);
                  }}
                  className={`font-mono text-xs truncate min-w-0 text-left cursor-pointer hover:underline ${
                    isSelected ? "text-violet-200" : "text-[var(--accent)]"
                  }`}
                >
                  {r.id}
                </button>
              </Tooltip>
              {r.git_sha ? (
                <FilterableValue
                  facet="commit"
                  value={r.git_sha.slice(0, 7)}
                  ctx={ctx}
                  tooltip={`Commit: ${r.git_sha}`}
                >
                  <span className="text-[11px] text-[var(--muted)] font-mono truncate">
                    {r.git_sha.slice(0, 7)}
                  </span>
                </FilterableValue>
              ) : (
                <span />
              )}
              {r.git_branch ? (
                <FilterableValue
                  facet="branch"
                  value={r.git_branch}
                  ctx={ctx}
                  tooltip={`Branch: ${r.git_branch}`}
                >
                  <span className="text-[11px] text-amber-400/70 font-mono truncate">
                    ⎇{" "}
                    {r.git_branch.length > 20
                      ? r.git_branch.slice(0, 19) + "…"
                      : r.git_branch}
                  </span>
                </FilterableValue>
              ) : (
                <span />
              )}
              <RunSummary run={r} />
              <div className="justify-self-end">
                <RunDurationCell run={r} />
              </div>
              <div className="justify-self-end">
                <RunTimestampBlock run={r} />
              </div>
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function RunSummary({ run }: { run: Run }) {
  if (run.error) {
    return (
      <div className="min-w-0 pl-4">
        <Tooltip
          content={
            <span className="whitespace-pre-wrap break-words">{run.error}</span>
          }
        >
          <div className="line-clamp-2 break-words font-mono text-[11px] text-red-400">
            {run.error}
          </div>
        </Tooltip>
      </div>
    );
  }
  if (run.annotation_count && run.top_annotation) {
    const list =
      run.annotations && run.annotations.length > 0
        ? run.annotations
        : [run.top_annotation];
    return (
      <div className="min-w-0 pl-4">
        <Tooltip
          content={
            <ul className="font-mono whitespace-pre-wrap break-words space-y-0.5">
              {list.map((a, i) => (
                <li key={i}>› {a}</li>
              ))}
            </ul>
          }
        >
          <div className="line-clamp-2 break-words font-mono text-[11px] text-cyan-300/90">
            {list.map((a, i) => (
              <span key={i}>
                {i > 0 && <span className="text-[var(--muted)] mx-1">·</span>}
                <span>› {a}</span>
              </span>
            ))}
          </div>
        </Tooltip>
      </div>
    );
  }
  return <span />;
}

function RunTimestampBlock({ run }: { run: Run }) {
  const timestamp = runTimestamp(run);
  const started = runStartedAt(run);
  const sinceTs = hasTimestamp(run.finished_at) ? run.finished_at : timestamp ?? "";
  if (!started) {
    return <span className="font-mono text-[11px] text-[var(--muted)]">Not started{timestamp ? ` · queued ${fmtAgo(timestamp)}` : ""}</span>;
  }
  return (
    <Tooltip content={<RunSummaryTip run={run} />}>
      <span className="font-mono tabular-nums text-[11px] text-[var(--muted)] inline-flex items-center gap-1 shrink-0">
        {fmtDatePrefix(run.started_at) && (
          <span className="text-[var(--foreground)]">
            {fmtDatePrefix(run.started_at)}
          </span>
        )}
        <span className="text-[var(--foreground)]">
          {fmtClock(run.started_at)}
        </span>
        <span>→</span>
        {hasTimestamp(run.finished_at) &&
          fmtDatePrefix(run.finished_at) &&
          fmtDatePrefix(run.finished_at) !== fmtDatePrefix(run.started_at) && (
            <span className="text-[var(--foreground)]">
              {fmtDatePrefix(run.finished_at)}
            </span>
          )}
        <span className="text-[var(--foreground)]">
          {hasTimestamp(run.finished_at) ? fmtClock(run.finished_at) : "--"}
        </span>
        <span>· {fmtAgo(sinceTs)}</span>
      </span>
    </Tooltip>
  );
}

function RunDurationCell({ run }: { run: Run }) {
  const now = useCurrentTime(!run.finished_at);
  const elapsedMs = runElapsedMs(run, now);
  if (elapsedMs === undefined || elapsedMs <= 0) return <span />;
  return (
    <Tooltip
      content={
        hasTimestamp(run.finished_at)
          ? `Duration: ${fmtMs(elapsedMs)}`
          : `Running for ${fmtMs(elapsedMs)}`
      }
    >
      <span className="font-mono tabular-nums text-[11px] text-[var(--muted)] truncate">
        {fmtMs(elapsedMs)}
      </span>
    </Tooltip>
  );
}

function KV({
  label,
  value,
  tip,
}: {
  label: string;
  value: string | number;
  tip?: string;
}) {
  const body = (
    <div className={tip ? "cursor-help" : undefined}>
      <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)]">
        {label}
      </div>
      <div className="font-mono text-xs mt-0.5">{value}</div>
    </div>
  );
  return tip ? <Tooltip content={tip}>{body}</Tooltip> : body;
}

function Panel({ children }: { children: React.ReactNode }) {
  return (
    <div className="bg-[var(--surface)] border border-[var(--border)] rounded-lg p-6 text-xs text-[var(--muted)]">
      {children}
    </div>
  );
}

function EmptyPanel({
  hasFilter,
  registered,
}: {
  hasFilter: boolean;
  registered: number | null;
}) {
  if (hasFilter) {
    return <Panel>No pipelines match the current filter.</Panel>;
  }
  if (registered === null) {
    return <Panel>No recent runs, and the registered pipelines could not be read.</Panel>;
  }
  return (
    <div className="bg-[var(--surface)] border border-[var(--border)] rounded-lg p-6 text-xs text-[var(--muted)] space-y-2">
      <p>No pipelines to show yet.</p>
      {registered === 0 && (
        <p>
          The pipelines registry is empty. That&apos;s expected for the prod
          dashboard pod, which runs outside a{" "}
          <code className="font-mono">.sparkwing</code> repo. Trigger a run from
          the CLI and it&apos;ll show up here.
        </p>
      )}
    </div>
  );
}

function Footer() {
  return (
    <div className="mt-4 pt-3 border-t border-[var(--border)] text-[10px] text-[var(--muted)] space-y-1">
      <p>
        Registry reads the nearest{" "}
        <code className="font-mono">.sparkwing/pipelines.yaml</code>; stats come
        from the last {RUNS_WINDOW} runs. Pipelines tagged{" "}
        <code className="font-mono">runs-only</code> have run at least once but
        aren&apos;t in the local registry (e.g. consumer-repo pipelines when
        viewing sparkwing&apos;s dashboard).
      </p>
      <p>
        Argument schemas are empty until compiled-binary introspection lands;
        the trigger form falls back to a free-text arg editor per pipeline.
      </p>
    </div>
  );
}

function TimeAgo({ ts }: { ts: string }) {
  const now = useCurrentTime();
  if (!hasTimestamp(ts)) return <span>Not started</span>;
  const sec = Math.floor((now - new Date(ts).getTime()) / 1000);
  if (sec < 60) return <span>{sec}s ago</span>;
  if (sec < 3600) return <span>{Math.floor(sec / 60)}m ago</span>;
  if (sec < 86_400) return <span>{Math.floor(sec / 3600)}h ago</span>;
  return <span>{Math.floor(sec / 86_400)}d ago</span>;
}

function formatDuration(ms: number): string {
  if (!ms) return "-";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)}s`;
  const m = Math.floor(ms / 60_000);
  const s = Math.round((ms - m * 60_000) / 1000);
  return `${m}m ${s}s`;
}
