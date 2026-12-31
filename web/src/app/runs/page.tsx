"use client";


import { openEventStream } from "@/lib/eventStream";
import {
  Suspense,
  memo,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { useFocusTrap } from "@/lib/useFocusTrap";
import { useRouter, useSearchParams } from "next/navigation";
import MarkdownBody from "@/components/MarkdownBody";
import PipelineOverview from "@/components/PipelineOverview";
import {
  type FilterCtx,
  type FilterFacet,
  FilterableValue,
  FILTER_URL_KEYS,
  FullFilterBar,
  activeFilterCount,
  buildGroupsFromState,
  clearAllFilters,
  computeOptions,
  repoLabel,
  useFilterCtx,
  useFilterDropdownState,
  useUrlFilterState,
} from "@/components/RunFilters";
import {
  type Node as RunNode,
  type NodeWorkStep,
  type Notice,
  type RunLogMatch,
  type RunsGrepMatch,
  type RunsGrepResponse,
  type Run,
  type RunDetail,
  RequestTimeoutError,
  cancelRun,
  deleteRun,
  getNodeLogCompleteness,
  getNodeLogs,
  getNodeStreamUrl,
  getRun,
  listRuns,
  planFailureHint,
  retryRun,
  TriggerRunError,
  searchRunLogs,
  skippedLogsNote,
  searchRunsGrep,
} from "@/lib/api";
import { useRunEvents } from "@/lib/useRunEvents";
import { groupStatus } from "@/lib/groupStatus";
import { startPoll } from "@/lib/poll";
import {
  type RunsPageRef,
  pageFromResponse,
  pageRefFromParams,
  pageRefParams,
  runListQuery,
} from "@/lib/runsPaging";
import { useCurrentTime } from "@/lib/useCurrentTime";
import { jobWaitText, waitingNode } from "@/lib/jobWait";
import { hasTimestamp, runElapsedMs, runStartedAt, runTimestamp } from "@/lib/runTime";
import {
  fmtAgo,
  fmtAgoShort,
  fmtClock,
  fmtDatePrefix,
  fmtDateTime,
  fmtFullDate,
  fmtMs,
  fmtMsCompact,
} from "@/lib/timeFormat";
import TriggerForm from "@/components/TriggerForm";
import StatusLabel from "@/components/StatusLabel";
import RunRequester from "@/components/RunRequester";
import DebugPausePanel from "@/components/DebugPausePanel";
import Tooltip from "@/components/Tooltip";
import RunRail from "@/components/RunRail";
import RunsListPlaceholder from "@/components/RunsListPlaceholder";
import ExecutionWaterfall from "@/components/ExecutionWaterfall";
import StepProgressBar from "@/components/StepProgressBar";
import ResourceChart from "@/components/ResourceChart";
import LogBucketView from "@/components/LogBucketView";
import LogCompletenessLine from "@/components/LogCompletenessLine";
import {
  completenessSettled,
  type LogCompleteness,
} from "@/lib/logCompleteness";
import SetupPanel from "@/components/SetupPanel";
import SummaryPanel, { NodeAttrChips } from "@/components/SummaryPanel";
import { parseLogLines } from "@/lib/logParser";
import ApprovalPane from "@/components/ApprovalPane";
import { toast } from "@/components/Toasts";
import ActionMenu from "@/components/ActionMenu";
import AttemptsDropdown from "@/components/AttemptsDropdown";
import {
  ExecutionAttributionPanel,
  ExecutionBadge,
  ExecutionIconPaths,
} from "@/components/ExecutionAttribution";
import { ansiToHtml, stripAnsi } from "@/lib/ansi";
import {
  compactExecutionDisplay,
  executionAttempts,
  executionDisplay,
} from "@/lib/executionAttribution";

const POLL_MS = 2000;
const DETAIL_FALLBACK_POLL_MS = 8000;
const EMPTY_NODES: RunNode[] = [];
const COLUMNS_KEY = "sparkwing:runs-columns";
type ColumnsMode = "expanded" | "runs-collapsed" | "collapsed";

function usePaneScrollbar() {
  const [scrolling, setScrolling] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => () => {
    if (timer.current) clearTimeout(timer.current);
  }, []);
  const onScroll = useCallback(() => {
    setScrolling(true);
    if (timer.current) clearTimeout(timer.current);
    timer.current = setTimeout(() => {
      setScrolling(false);
      timer.current = null;
    }, 800);
  }, []);
  return { scrolling, onScroll };
}

// runLabel names a run for assistive technology wherever its row is only a dot or a card.
function runLabel(r: Run): string {
  return `${r.repo || r.github_repo || "unknown"} / ${r.pipeline} / ${r.git_branch || "unknown branch"} / ${runStartedAt(r) ? fmtFullDate(r.started_at) : `Not started · Queued ${fmtFullDate(runTimestamp(r) ?? "")}`} / ${r.status === "dry_run" ? "dry run" : r.status}`;
}

function statusDot(status: string): string {
  switch (status) {
    case "success":
    case "complete":
      return "bg-green-400";
    case "dry_run":
      return "bg-violet-400";
    case "failed":
      return "bg-red-400";
    case "running":
    case "claimed":
      return "bg-indigo-400 animate-pulse";
    case "pending":
    case "ready":
    case "approval_pending":
      return "bg-yellow-400 animate-pulse";
    case "memoized":
      return "bg-teal-300";
    case "paused":
      return "bg-yellow-400 animate-pulse ring-2 ring-yellow-400/60";
    case "cancelled":
      return "bg-gray-400";
    default:
      return "bg-gray-500";
  }
}

function outcomeDot(outcome: string, status: string, reused = false): string {
  if (reused) return "bg-teal-300";
  if (outcome) return statusDot(outcome === "success" ? "success" : outcome);
  return statusDot(status);
}

function collectNodeAnnotations(
  n: RunNode,
): { stepID: string | null; text: string }[] {
  const out: { stepID: string | null; text: string }[] = [];
  const stepTexts = new Set<string>();
  for (const s of n.work?.steps ?? []) {
    for (const a of s.annotations ?? []) {
      out.push({ stepID: s.id, text: a });
      stepTexts.add(a);
    }
  }
  for (const a of n.annotations ?? []) {
    if (stepTexts.has(a)) continue;
    out.push({ stepID: null, text: a });
  }
  return out;
}

function nodeDuration(n: RunNode): number {
  if (n.duration_ms) return n.duration_ms;
  if (hasTimestamp(n.started_at)) {
    const s = new Date(n.started_at).getTime();
    const e = n.finished_at ? new Date(n.finished_at).getTime() : Date.now();
    return Math.max(0, e - s);
  }
  return 0;
}

export default function PipelinesPage() {
  return (
    <Suspense>
      <RunsRoute />
    </Suspense>
  );
}

type RunsView = "activity" | "pipelines" | "search";

function RunsRoute() {
  const searchParams = useSearchParams();
  const router = useRouter();
  const rawView = searchParams.get("view");
  const view: RunsView =
    rawView === "pipelines"
      ? "pipelines"
      : rawView === "search"
        ? "search"
        : "activity";

  const setView = (next: RunsView) => {
    const params = new URLSearchParams(searchParams.toString());
    if (next === "activity") {
      params.delete("view");
    } else {
      params.set("view", next);
    }
    if (next !== "activity") params.delete("node");
    const qs = params.toString();
    router.push(qs ? `/runs?${qs}` : "/runs");
  };

  const pivotTabs = (
    <div className="flex items-center gap-1 shrink-0">
      <PivotTab
        label="Activity"
        active={view === "activity"}
        onClick={() => setView("activity")}
      />
      <PivotTab
        label="Overview"
        active={view === "pipelines"}
        onClick={() => setView("pipelines")}
      />
      <PivotTab
        label="Search"
        active={view === "search"}
        onClick={() => setView("search")}
      />
      <span className="mx-2 h-5 w-px bg-[var(--border)]" />
    </div>
  );

  if (view === "pipelines") return <PipelineOverview pivotTabs={pivotTabs} />;
  if (view === "search") return <RunsSearchView pivotTabs={pivotTabs} />;
  return <Pipelines pivotTabs={pivotTabs} />;
}

function PivotTab({
  label,
  active,
  onClick,
}: {
  label: string;
  active: boolean;
  onClick: () => void;
}) {
  return (
    <button
      onClick={onClick}
      className={`text-xs px-3 py-2 border-b-2 transition-colors -mb-px ${
        active
          ? "border-cyan-400 text-[var(--foreground)] font-semibold"
          : "border-transparent text-[var(--muted)] hover:text-[var(--foreground)]"
      }`}
    >
      {label}
    </button>
  );
}

function Pipelines({ pivotTabs }: { pivotTabs: React.ReactNode }) {
  const searchParams = useSearchParams();
  const router = useRouter();
  const [runs, setRuns] = useState<Run[]>([]);
  const [detail, setDetail] = useState<RunDetail | null>(null);
  const initialRun = searchParams.get("run");
  const [selectedRun, setSelectedRun] = useState<string | null>(initialRun);
  const [checkedRuns, setCheckedRuns] = useState<Set<string>>(() =>
    initialRun ? new Set([initialRun]) : new Set(),
  );
  const toggleChecked = (id: string) => {
    setCheckedRuns((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };
  const [selectedNode, setSelectedNode] = useState<string | null>(
    searchParams.get("node"),
  );
  const [selectedStep, setSelectedStep] = useState<string | null>(null);
  const selfWritten = useRef<string[]>([]);
  const writeParams = useCallback(
    (updates: Record<string, string | null>) => {
      const base =
        typeof window === "undefined"
          ? ""
          : window.location.search.replace(/^\?/, "");
      const next = new URLSearchParams(base);
      for (const [k, v] of Object.entries(updates)) {
        if (v) next.set(k, v);
        else next.delete(k);
      }
      const qs = next.toString();
      selfWritten.current = [...selfWritten.current.slice(-7), qs];
      router.replace(qs ? `/runs?${qs}` : "/runs", { scroll: false });
    },
    [router],
  );
  const selectNode = useCallback(
    (id: string | null) => {
      setSelectedNode(id);
      setSelectedStep(null);
      writeParams({ node: id });
    },
    [writeParams],
  );
  const selectStep = useCallback(
    (nodeId: string, stepId: string | null) => {
      setSelectedNode(nodeId);
      setSelectedStep(stepId);
      writeParams({ node: nodeId });
    },
    [writeParams],
  );
  const queryString = searchParams.toString();
  const selectionRef = useRef({ run: selectedRun, node: selectedNode });
  selectionRef.current = { run: selectedRun, node: selectedNode };
  useEffect(() => {
    const mine = selfWritten.current.indexOf(queryString);
    if (mine >= 0) {
      selfWritten.current.splice(mine, 1);
      return;
    }
    const params = new URLSearchParams(queryString);
    const urlRun = params.get("run");
    const urlNode = params.get("node");
    if (urlRun !== selectionRef.current.run) {
      setSelectedRun(urlRun);
      if (urlRun) setCheckedRuns(new Set([urlRun]));
    }
    if (urlNode !== selectionRef.current.node) {
      setSelectedNode(urlNode);
      setSelectedStep(null);
    }
  }, [queryString]);

  const filterState = useUrlFilterState();
  const { openDropdown, setOpenDropdown, filterRef } = useFilterDropdownState();
  const [showTrigger, setShowTrigger] = useState(false);
  const [showNewRun, setShowNewRun] = useState(false);
  const newRunDialogRef = useRef<HTMLDivElement>(null);
  useFocusTrap(newRunDialogRef, showNewRun);
  useEffect(() => {
    if (!showNewRun) return;
    const close = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        setShowNewRun(false);
      }
    };
    document.addEventListener("keydown", close);
    return () => document.removeEventListener("keydown", close);
  }, [showNewRun]);
  const [pendingLogFocus, setPendingLogFocus] = useState<{
    nodeID: string;
    stepID: string | null;
    line: number;
  } | null>(null);
  const consumePendingLogFocus = useCallback(
    () => setPendingLogFocus(null),
    [],
  );
  const adoptPendingLogFocus = useCallback(
    (focus: { nodeID: string; stepID: string | null }) => {
      setSelectedNode(focus.nodeID);
      setSelectedStep(focus.stepID);
    },
    [],
  );
  useEffect(() => {
    if (typeof window === "undefined") return;
    const raw = sessionStorage.getItem("sparkwing.searchResultFocus");
    if (!raw) return;
    sessionStorage.removeItem("sparkwing.searchResultFocus");
    try {
      const parsed = JSON.parse(raw) as {
        nodeID: string;
        stepID?: string | null;
        line: number;
      };
      if (parsed.nodeID && typeof parsed.line === "number") {
        setPendingLogFocus({
          nodeID: parsed.nodeID,
          stepID: parsed.stepID ?? null,
          line: parsed.line,
        });
      }
    } catch {
    }
  }, []);

  const pageRef = useMemo(
    () => pageRefFromParams(new URLSearchParams(queryString)),
    [queryString],
  );
  const viewKey = useMemo(() => {
    const params = new URLSearchParams(queryString);
    return [...FILTER_URL_KEYS, "older", "newer"]
      .map((k) => params.get(k) ?? "")
      .join("\u0000");
  }, [queryString]);
  const [runsPage, setRunsPage] = useState<{
    older: RunsPageRef | null;
    newer: RunsPageRef | null;
  }>({ older: null, newer: null });
  // A failure belongs to the view that produced it, so a new filter or page starts
  // from its own loading state rather than an older view's error.
  const [runsFailure, setRunsFailure] = useState<{
    view: string;
    message: string;
    timeout: boolean;
  } | null>(null);
  const runsError = runsFailure?.view === viewKey ? runsFailure : null;
  const [loadedView, setLoadedView] = useState<string | null>(null);
  const [detailError, setDetailError] = useState<string | null>(null);
  const [missingRun, setMissingRun] = useState<string | null>(null);
  const runsRequest = useRef({ filterState, pageRef, viewKey });
  runsRequest.current = { filterState, pageRef, viewKey };
  const runsSeq = useRef({ next: 0, applied: 0 });
  const runsPaneRef = useRef<HTMLDivElement | null>(null);
  const scrollAnchor = useRef<{ id: string; top: number } | null>(null);
  const captureScrollAnchor = () => {
    const pane = runsPaneRef.current;
    scrollAnchor.current = null;
    if (!pane || pane.scrollTop <= 0) return;
    const paneTop = pane.getBoundingClientRect().top;
    for (const row of pane.querySelectorAll<HTMLElement>("[data-run-id]")) {
      const box = row.getBoundingClientRect();
      if (box.bottom > paneTop && row.dataset.runId) {
        scrollAnchor.current = { id: row.dataset.runId, top: box.top - paneTop };
        return;
      }
    }
  };
  useLayoutEffect(() => {
    const anchor = scrollAnchor.current;
    const pane = runsPaneRef.current;
    scrollAnchor.current = null;
    if (!anchor || !pane) return;
    const row = pane.querySelector<HTMLElement>(
      `[data-run-id="${CSS.escape(anchor.id)}"]`,
    );
    if (!row) return;
    const moved =
      row.getBoundingClientRect().top - pane.getBoundingClientRect().top - anchor.top;
    pane.scrollTop += moved;
  }, [runs]);

  const refresh = useCallback(async () => {
    const { filterState: filters, pageRef: ref, viewKey: key } = runsRequest.current;
    const seq = ++runsSeq.current.next;
    let fetched: Run[] = [];
    let page: ReturnType<typeof pageFromResponse> | null = null;
    try {
      fetched = await listRuns(runListQuery(filters, ref));
      page = pageFromResponse(fetched, ref);
    } catch (e) {
      if (runsRequest.current.viewKey === key && seq > runsSeq.current.applied) {
        const message = e instanceof Error ? e.message : String(e);
        const timeout = e instanceof RequestTimeoutError;
        setRunsFailure({
          view: key,
          timeout,
          message: timeout
            ? `${message} ${ref.kind === "latest" ? "Retrying automatically." : "Use Refresh to try again."}`
            : message,
        });
      }
      return;
    }
    if (runsRequest.current.viewKey !== key || seq < runsSeq.current.applied) return;
    runsSeq.current.applied = seq;
    captureScrollAnchor();
    setRuns(page.runs);
    setRunsPage({ older: page.older, newer: page.newer });
    setRunsFailure(null);
    setLoadedView(key);
    if (ref.kind === "newer" && page.atLatest) {
      writeParams(pageRefParams({ kind: "latest" }));
    }
  }, [writeParams]);

  const goToPage = (ref: RunsPageRef) => {
    const next = new URLSearchParams(window.location.search.replace(/^\?/, ""));
    for (const [k, v] of Object.entries(pageRefParams(ref))) {
      if (v) next.set(k, v);
      else next.delete(k);
    }
    const qs = next.toString();
    router.push(qs ? `/runs?${qs}` : "/runs", { scroll: false });
  };

  const detailSelectionRef = useRef({ runID: selectedRun });
  const detailRequestRef = useRef({ next: 0, committed: 0 });
  const loadDetail = useCallback(async (runID: string) => {
    const selection = detailSelectionRef.current;
    const request = ++detailRequestRef.current.next;
    let d: RunDetail | null;
    try {
      d = await getRun(runID);
    } catch (error) {
      if (detailSelectionRef.current === selection && selection.runID === runID && request >= detailRequestRef.current.committed) {
        setDetailError(error instanceof Error ? error.message : "Could not load the run. Try again.");
      }
      return;
    }
    if (
      detailSelectionRef.current !== selection ||
      selection.runID !== runID ||
      request < detailRequestRef.current.committed
    ) {
      return;
    }
    detailRequestRef.current.committed = request;
    setMissingRun(d ? null : runID);
    setDetail(d);
    setDetailError(null);
  }, []);

  const pollsForNewRuns = pageRef.kind === "latest";
  useEffect(() => {
    runsPaneRef.current?.scrollTo({ top: 0 });
    // perf: only the newest page can gain runs; an older page holds still until asked.
    if (!pollsForNewRuns) {
      refresh();
      return;
    }
    return startPoll(refresh, POLL_MS);
  }, [refresh, viewKey, pollsForNewRuns]);

  const [runProgress, setRunProgress] = useState<
    Record<string, { done: number; total: number }>
  >({});
  useEffect(() => {
    let cancelled = false;
    const running = runs.filter((r) => r.status === "running");
    if (running.length === 0) return;
    const fetchAll = async () => {
      const updates = await Promise.all(
        running.map(async (r) => {
          const d = await getRun(r.id).catch(() => null);
          if (!d) return null;
          const total = d.nodes.length;
          const done = d.nodes.filter((n) =>
            ["success", "memoized", "failed", "cancelled", "skipped", "superseded"].includes(n.status),
          ).length;
          return [r.id, { done, total }] as const;
        }),
      );
      if (cancelled) return;
      setRunProgress((prev) => {
        const next = { ...prev };
        for (const u of updates) if (u) next[u[0]] = u[1];
        return next;
      });
    };
    fetchAll();
    return () => {
      cancelled = true;
    };
  }, [runs]);

  useEffect(() => {
    detailSelectionRef.current = { runID: selectedRun };
    setDetailError(null);
    if (!selectedRun) {
      setDetail(null);
      return;
    }
    loadDetail(selectedRun);
    const i = setInterval(() => {
      if (!document.hidden) loadDetail(selectedRun);
    }, DETAIL_FALLBACK_POLL_MS);
    return () => clearInterval(i);
  }, [selectedRun, loadDetail]);

  const refetchState = useRef<{
    runID: string | null;
    inFlight: boolean;
    stale: boolean;
  }>({
    runID: null,
    inFlight: false,
    stale: false,
  });
  const kickRefetch = useCallback(() => {
    if (!selectedRun) return;
    if (refetchState.current.runID !== selectedRun) {
      refetchState.current = {
        runID: selectedRun,
        inFlight: false,
        stale: false,
      };
    }
    if (refetchState.current.inFlight) {
      refetchState.current.stale = true;
      return;
    }
    const runID = selectedRun;
    const run = async () => {
      refetchState.current.inFlight = true;
      try {
        await loadDetail(runID);
      } finally {
        if (refetchState.current.runID !== runID) return;
        refetchState.current.inFlight = false;
        if (refetchState.current.stale) {
          refetchState.current.stale = false;
          run();
        }
      }
    };
    run();
  }, [selectedRun, loadDetail]);

  useRunEvents(selectedRun, {
    onEvent: () => {
      if (document.hidden) return;
      kickRefetch();
    },
  });

  const options = computeOptions(runs);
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
  // safety: the previous run's detail holds the panes steady only while the new run's request is pending;
  // a refused request or a missing run must never leave it standing in for the selected run.
  const activeDetail =
    selectedRun && detail && (detail.run.id === selectedRun || !detailError) ? detail : null;
  const detailRun = activeDetail?.run ?? null;
  const topLevel = useMemo(() => {
    const withSelected =
      detailRun &&
      detailRun.id === selectedRun &&
      !runs.some((r) => r.id === detailRun.id)
        ? [detailRun, ...runs]
        : runs;
    return withSelected === runs
      ? runs
      : [...withSelected].sort(
          (a, b) =>
            Date.parse(runTimestamp(b) ?? "") - Date.parse(runTimestamp(a) ?? ""),
        );
  }, [runs, detailRun, selectedRun]);
  const activeCount = activeFilterCount(filterState);

  const scrolledForRef = useRef<string | null>(null);
  useEffect(() => {
    if (!selectedRun) return;
    if (runs.length === 0) return;
    if (scrolledForRef.current === selectedRun) return;
    if (!topLevel.some((r) => r.id === selectedRun)) return;
    const el = document.querySelector(
      `[data-run-id="${selectedRun}"]`,
    ) as HTMLElement | null;
    if (!el) return;
    scrolledForRef.current = selectedRun;
    el.scrollIntoView({ block: "center", behavior: "smooth" });
  }, [selectedRun, topLevel, runs.length]);

  const detailRunRow = activeDetail?.run ?? null;
  const listedRun = detailRunRow ? runs.find((r) => r.id === detailRunRow.id) : undefined;
  const run = useMemo(
    () => (detailRunRow ? { ...listedRun, ...detailRunRow } : null),
    [detailRunRow, listedRun],
  );
  const paneOpen = !!selectedRun;
  const [columnsPreference, setColumnsPreference] = useState<ColumnsMode | null>(null);
  const [narrowViewport, setNarrowViewport] = useState(false);
  const [runsFullReady, setRunsFullReady] = useState(true);
  const [nodesFullReady, setNodesFullReady] = useState(true);
  const runsScrollbar = usePaneScrollbar();
  const nodesScrollbar = usePaneScrollbar();
  useLayoutEffect(() => {
    const query = window.matchMedia("(max-width: 1099px)");
    const update = () => setNarrowViewport(query.matches);
    update();
    query.addEventListener("change", update);
    try {
      const saved = window.localStorage.getItem(COLUMNS_KEY);
      if (saved === "expanded" || saved === "runs-collapsed" || saved === "collapsed") {
        setColumnsPreference(saved);
      }
    } catch {
      // Storage may be unavailable in private browsing.
    }
    return () => query.removeEventListener("change", update);
  }, []);
  const columnsMode = columnsPreference ?? (narrowViewport ? "collapsed" : "expanded");
  const runsCollapsed = columnsMode !== "expanded";
  const nodesCollapsed = columnsMode === "collapsed";
  useLayoutEffect(() => {
    const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (runsCollapsed) setRunsFullReady(false);
    else if (reducedMotion) setRunsFullReady(true);
    if (nodesCollapsed) setNodesFullReady(false);
    else if (reducedMotion) setNodesFullReady(true);
  }, [runsCollapsed, nodesCollapsed]);
  const showRunsRail = runsCollapsed || !runsFullReady;
  const showNodesRail = nodesCollapsed || !nodesFullReady;
  const setColumnsMode = (next: ColumnsMode) => {
    if (next === "expanded") {
      setRunsFullReady(!runsCollapsed);
      setNodesFullReady(!nodesCollapsed);
    }
    setColumnsPreference(next);
    if (next === "expanded" && window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      setRunsFullReady(true);
      setNodesFullReady(true);
    }
    try {
      window.localStorage.setItem(COLUMNS_KEY, next);
    } catch {
      // The control still works when storage is unavailable.
    }
  };
  const toggleColumns = () => {
    setColumnsMode(
      columnsMode === "expanded"
        ? "runs-collapsed"
        : columnsMode === "runs-collapsed"
          ? "collapsed"
          : "expanded",
    );
  };
  const nextColumnsAction = columnsMode === "expanded"
    ? "Collapse Runs"
    : columnsMode === "runs-collapsed"
      ? "Collapse Nodes"
      : "Expand Runs and Nodes";
  const [paneExpanding, setPaneExpanding] = useState(false);
  const hadOpenPane = useRef(paneOpen);
  useLayoutEffect(() => {
    if (
      hadOpenPane.current &&
      !paneOpen &&
      !window.matchMedia("(prefers-reduced-motion: reduce)").matches
    ) {
      setPaneExpanding(true);
    }
    hadOpenPane.current = paneOpen;
  }, [paneOpen]);
  const nodes = activeDetail?.nodes ?? EMPTY_NODES;
  const node = nodes.find((n) => n.id === selectedNode) || null;
  const { ids: reusedNodeIDs, priorRunID: reusedPriorRunID } =
    useReusedNodeIDs(run);

  const filterCtx = useFilterCtx(filterState);

  const [focusedRun, setFocusedRun] = useState<string | null>(null);
  const [focusedNode, setFocusedNode] = useState<string | null>(null);
  const [focusedColumn, setFocusedColumn] = useState<"runs" | "nodes">("runs");
  const [tab, setTab] = useState<TabKey>("summary");
  const topLevelRef = useRef(topLevel);
  topLevelRef.current = topLevel;
  const nodesRef = useRef(nodes);
  nodesRef.current = nodes;
  const focusedRunRef = useRef(focusedRun);
  focusedRunRef.current = focusedRun;
  const focusedNodeRef = useRef(focusedNode);
  focusedNodeRef.current = focusedNode;
  const focusedColumnRef = useRef(focusedColumn);
  focusedColumnRef.current = focusedColumn;
  const tabRef = useRef(tab);
  tabRef.current = tab;
  const visibleTabs = useMemo(() => buildVisibleTabs(nodes), [nodes]);
  const visibleTabsRef = useRef(visibleTabs);
  visibleTabsRef.current = visibleTabs;
  const selectedRunRef = useRef(selectedRun);
  selectedRunRef.current = selectedRun;
  const selectedNodeRef = useRef(selectedNode);
  selectedNodeRef.current = selectedNode;
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (showNewRun) return;
      const t = e.target as HTMLElement | null;
      const tag = t?.tagName;
      const scrollPane = t?.closest<HTMLElement>(".pane-scrollbar");
      if (
        tag === "INPUT" ||
        tag === "TEXTAREA" ||
        tag === "SELECT" ||
        t?.closest('button, a, [role="button"], [role="link"]') ||
        (scrollPane &&
          scrollPane.getAttribute("aria-label") !== "Runs pane" &&
          scrollPane.getAttribute("aria-label") !== "Nodes pane") ||
        t?.isContentEditable
      )
        return;
      const runs = topLevelRef.current;
      const ns = nodesRef.current;
      const col = focusedColumnRef.current;
      const tabs = visibleTabsRef.current;
      if (e.key === "Tab") {
        if (scrollPane || !selectedRunRef.current || tabs.length === 0) return;
        e.preventDefault();
        const cur = tabRef.current;
        const idx = tabs.findIndex((t) => t.key === cur);
        const base = idx < 0 ? 0 : idx;
        const nextIdx = e.shiftKey
          ? (base - 1 + tabs.length) % tabs.length
          : (base + 1) % tabs.length;
        const next = tabs[nextIdx];
        if (next) setTab(next.key);
        return;
      }
      if (e.key === "h" || e.key === "ArrowLeft") {
        e.preventDefault();
        if (col === "nodes") setFocusedColumn("runs");
        return;
      }
      if (e.key === "l" || e.key === "ArrowRight") {
        if (!selectedRunRef.current) return;
        e.preventDefault();
        if (col === "runs" && ns.length > 0) {
          setFocusedColumn("nodes");
          if (!focusedNodeRef.current) {
            const sel = selectedNodeRef.current;
            const landing =
              sel && ns.some((n) => n.id === sel) ? sel : ns[0].id;
            setFocusedNode(landing);
          }
        }
        return;
      }
      if (col === "nodes" && ns.length > 0) {
        const cur =
          focusedNodeRef.current ?? selectedNodeRef.current ?? ns[0].id;
        const idx = ns.findIndex((n) => n.id === cur);
        if (e.key === "j" || e.key === "ArrowDown") {
          e.preventDefault();
          let next: string;
          if (!focusedNodeRef.current) next = ns[0].id;
          else next = ns[Math.min(idx + 1, ns.length - 1)].id;
          setFocusedNode(next);
          selectNode(next);
        } else if (e.key === "k" || e.key === "ArrowUp") {
          e.preventDefault();
          let next: string;
          if (!focusedNodeRef.current) next = ns[0].id;
          else next = ns[Math.max(idx - 1, 0)].id;
          setFocusedNode(next);
          selectNode(next);
        } else if (e.key === "Enter") {
          e.preventDefault();
          if (!focusedNodeRef.current) {
            selectNode(null);
            return;
          }
          selectNode(focusedNodeRef.current);
        } else if (e.key === "Escape") {
          if (selectedNodeRef.current) {
            selectNode(null);
          } else if (selectedRunRef.current) {
            setFocusedColumn("runs");
            selectRunRef.current(null);
          } else {
            setFocusedColumn("runs");
            setFocusedNode(null);
          }
        }
        return;
      }
      if (runs.length === 0) return;
      const cur = focusedRunRef.current ?? selectedRunRef.current ?? runs[0].id;
      const idx = runs.findIndex((r) => r.id === cur);
      if (e.key === "j" || e.key === "ArrowDown") {
        e.preventDefault();
        const i = idx < 0 ? 0 : Math.min(idx + 1, runs.length - 1);
        setFocusedRun(runs[i].id);
        selectRunRef.current(runs[i].id);
      } else if (e.key === "k" || e.key === "ArrowUp") {
        e.preventDefault();
        const i = idx < 0 ? 0 : Math.max(idx - 1, 0);
        setFocusedRun(runs[i].id);
        selectRunRef.current(runs[i].id);
      } else if (e.key === "Enter") {
        e.preventDefault();
        const target = focusedRunRef.current ?? runs[0].id;
        if (!target) return;
        if (selectedRunRef.current === target) selectRunRef.current(null);
        else selectRunRef.current(target);
      } else if (e.key === "Escape") {
        if (selectedRunRef.current) selectRunRef.current(null);
        else setFocusedRun(null);
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [selectNode, showNewRun]);

  useEffect(() => {
    if (!focusedRun) return;
    const el = document.querySelector(
      `[data-run-id="${focusedRun}"]`,
    ) as HTMLElement | null;
    if (!el) return;
    el.scrollIntoView({ block: "nearest", behavior: "smooth" });
  }, [focusedRun]);

  useEffect(() => {
    if (!focusedNode) return;
    const el = document.querySelector(
      `[data-node-id="${focusedNode}"]`,
    ) as HTMLElement | null;
    if (!el) return;
    el.scrollIntoView({ block: "nearest", behavior: "smooth" });
  }, [focusedNode]);

  useEffect(() => {
    const el = document.querySelector(
      `[data-tab-key="${tab}"]`,
    ) as HTMLElement | null;
    el?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [tab]);

  const prevSelectedNodeRef = useRef(selectedNode);
  useEffect(() => {
    if (prevSelectedNodeRef.current && !selectedNode) setFocusedNode(null);
    prevSelectedNodeRef.current = selectedNode;
  }, [selectedNode]);

  const selectRun = (id: string | null) => {
    setSelectedRun(id);
    setSelectedNode(null);
    setSelectedStep(null);
    if (id) setCheckedRuns(new Set([id]));
    writeParams({ run: id, node: null });
  };
  const selectRunRef = useRef(selectRun);
  selectRunRef.current = selectRun;

  useEffect(() => {
    const handler = (e: Event) => {
      const ce = e as CustomEvent<string>;
      const id = ce.detail;
      if (typeof id !== "string" || !id) return;
      selectRunRef.current(id);
    };
    window.addEventListener(SELECT_RUN_EVENT, handler);
    return () => window.removeEventListener(SELECT_RUN_EVENT, handler);
  }, []);

  return (
    <div className="flex flex-col flex-1 overflow-hidden">
      {showNewRun && typeof document !== "undefined" && createPortal(
        <div
          className="fixed inset-0 z-[100] flex items-center justify-center bg-black/70 p-4"
          onMouseDown={(event) => {
            if (event.target === event.currentTarget) setShowNewRun(false);
          }}
        >
          <div ref={newRunDialogRef} tabIndex={-1} role="dialog" aria-modal="true" aria-label="Start a run" className="w-full max-w-2xl max-h-[calc(100vh-2rem)] overflow-y-auto shadow-2xl">
            <TriggerForm
              onTriggered={() => {
                toast("Run submitted", "success");
                window.dispatchEvent(new CustomEvent("sparkwing:runs-changed"));
                refresh();
              }}
              onClose={() => setShowNewRun(false)}
            />
          </div>
        </div>,
        document.body,
      )}
      {detailError && (
        <div role="alert" className="px-3 py-2 text-xs text-red-400 border-b border-[var(--border)]">
          {detailError}
        </div>
      )}
      <div
        ref={filterRef}
        className="border-b border-[var(--border)] flex flex-wrap items-center bg-[var(--surface)] shrink-0"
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
          trailingActions={
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                onClick={() => setShowNewRun(true)}
                aria-expanded={showNewRun}
                aria-haspopup="dialog"
                className="text-[10px] px-2 py-1 rounded border border-green-500/30 bg-green-500/10 text-green-400 hover:bg-green-500/20 transition-colors shrink-0"
              >
                + Start a run
              </button>
              {topLevel.length > 0 && (
                <label className="flex items-center gap-1.5 text-[10px] text-[var(--muted)] cursor-pointer shrink-0">
                  <input
                    type="checkbox"
                    ref={(el) => {
                      if (!el) return;
                      el.indeterminate =
                        checkedRuns.size > 0 &&
                        !topLevel.every((r) => checkedRuns.has(r.id));
                    }}
                    checked={checkedRuns.size > 0}
                    onChange={() => {
                      if (checkedRuns.size > 0) setCheckedRuns(new Set());
                      else setCheckedRuns(new Set(topLevel.map((r) => r.id)));
                    }}
                    aria-label="select all"
                    className="cursor-pointer accent-violet-500"
                  />
                  <span>
                    {checkedRuns.size > 0
                      ? `${checkedRuns.size} of ${topLevel.length} selected`
                      : `${topLevel.length} runs`}
                  </span>
                </label>
              )}
              <RetryButton
                key={[...checkedRuns][0] ?? ""}
                runId={[...checkedRuns][0] ?? ""}
                disabled={checkedRuns.size !== 1}
                onDone={refresh}
              />
              <ActionMenu
                align="end"
                title={
                  checkedRuns.size === 1
                    ? "Delete this run?"
                    : `Delete ${checkedRuns.size} runs?`
                }
                items={[
                  {
                    label:
                      checkedRuns.size === 1
                        ? "Yes, delete it"
                        : `Yes, delete ${checkedRuns.size} runs`,
                    description:
                      "Logs and node history are removed permanently.",
                    tone: "danger",
                    onSelect: async () => {
                      const ids = [...checkedRuns];
                      if (ids.length === 0) return;
                      const results = await Promise.allSettled(
                        ids.map((id) => deleteRun(id)),
                      );
                      const rejected = results.filter(
                        (r): r is PromiseRejectedResult =>
                          r.status === "rejected",
                      );
                      const failed = rejected.length;
                      const ok = results.length - failed;
                      const firstReason = rejected[0]?.reason;
                      const reason =
                        firstReason instanceof Error
                          ? `: ${firstReason.message}`
                          : "";
                      if (failed === 0) {
                        toast(
                          ok === 1 ? "Run deleted" : `${ok} runs deleted`,
                          "success",
                        );
                      } else if (ok === 0) {
                        toast(
                          failed === 1
                            ? `Delete failed${reason}`
                            : `Delete failed for ${failed} runs${reason}`,
                          "error",
                        );
                      } else {
                        toast(
                          `Deleted ${ok}, ${failed} failed${reason}`,
                          "error",
                        );
                      }
                      setCheckedRuns(new Set());
                      if (run && ids.includes(run.id)) {
                        selectRun(null);
                      }
                      refresh();
                    },
                  },
                  { label: "Cancel", onSelect: () => {} },
                ]}
                trigger={(open, toggle) => (
                  <button
                    disabled={checkedRuns.size === 0}
                    onClick={(e) => {
                      e.stopPropagation();
                      toggle();
                    }}
                    aria-expanded={open}
                    title={
                      checkedRuns.size === 0
                        ? "Select one or more runs to delete"
                        : `Delete ${checkedRuns.size} run${checkedRuns.size === 1 ? "" : "s"}`
                    }
                    className={`text-[10px] px-2 py-1 rounded border transition-colors disabled:opacity-40 disabled:cursor-not-allowed ${
                      open
                        ? "border-rose-400 text-rose-300 bg-rose-500/10"
                        : "border-[var(--border)] text-[var(--muted)] hover:text-rose-300 hover:border-rose-400"
                    }`}
                  >
                    ✕ Delete
                  </button>
                )}
              />
            </div>
          }
        />
      </div>

      <div className="flex flex-1 overflow-hidden">
        {
                                                            }
        <div
          id="runs-column"
          className={`${paneOpen ? (runsCollapsed ? "w-8 shrink-0" : "w-52 shrink-0") : "flex-1"} border-r border-[var(--border)] flex flex-col transition-[width,flex-grow] duration-200 motion-reduce:transition-none`}
          onTransitionEnd={(event) => {
            if (event.target === event.currentTarget) {
              if (event.propertyName === "flex-grow") setPaneExpanding(false);
              if (event.propertyName === "width" && !runsCollapsed) setRunsFullReady(true);
            }
          }}
        >
          {/* The bar keeps its height without a pane so opening a run does not push the rows down. */}
          <div className="h-8 shrink-0 border-b border-[var(--border)]">
            {paneOpen && (
              <Tooltip content={nextColumnsAction}>
                <button
                  type="button"
                  onClick={toggleColumns}
                  aria-label={nextColumnsAction}
                  aria-controls="runs-column nodes-column"
                  title={nextColumnsAction}
                  className="w-8 h-8 flex items-center justify-center text-[var(--muted)] hover:text-[var(--foreground)] focus-visible:outline-2 focus-visible:outline-violet-300"
                >
                  <svg aria-hidden="true" viewBox="0 0 24 24" className="w-4 h-4" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round">
                    <rect x="2.5" y="3" width="19" height="18" rx="2" />
                    <path d="M8.5 3v18" />
                  </svg>
                </button>
              </Tooltip>
            )}
          </div>
          {showRunsRail && paneOpen ? (
            <div className="pane-scrollbar flex-1 overflow-y-auto overflow-x-hidden" tabIndex={0} aria-label="Runs pane" data-scrolling={runsScrollbar.scrolling} onScroll={runsScrollbar.onScroll}>
              <RunRail
                kind="runs"
                items={topLevel.map((r) => ({
                  id: r.id,
                  label: runLabel(r),
                  dotClass: statusDot(r.status),
                }))}
                selectedID={selectedRun}
                onSelect={(id) => {
                  setFocusedRun(id);
                  setFocusedColumn("runs");
                  selectRun(id === selectedRun ? null : id);
                }}
              />
            </div>
          ) : (
          <>
          <div ref={runsPaneRef} className="pane-scrollbar flex-1 overflow-y-auto" tabIndex={0} aria-label="Runs pane" data-scrolling={runsScrollbar.scrolling} onScroll={runsScrollbar.onScroll}>
            {runsError && (
              <div role="alert" className={`px-3 py-2 text-xs font-mono border-b border-[var(--border)] ${runsError.timeout ? "text-[var(--warning)]" : "text-red-400"}`}>
                {runsError.message}
              </div>
            )}
            <div role="list" aria-label="Runs">
            {topLevel.map((r) => {
              const isActive = selectedRun === r.id;
              const isChecked = checkedRuns.has(r.id);
              const isFocused = focusedRun === r.id;
              const isActiveFocus = isFocused && focusedColumn === "runs";
              const label = runLabel(r);
              return (
                <div
                  key={r.id}
                  role="listitem"
                  data-run-id={r.id}
                  onClick={() => {
                    setFocusedRun(r.id);
                    setFocusedColumn("runs");
                    selectRun(isActive ? null : r.id);
                  }}
                  className={`relative min-h-14 lg:h-14 overflow-hidden px-3 py-2 border-b border-[var(--border)] border-l-4 cursor-pointer hover:bg-[var(--surface-raised)] transition-colors flex items-start gap-2 ${
                    isChecked
                      ? "bg-violet-500/15 border-l-violet-400"
                      : "border-l-transparent"
                  } ${
                    isActiveFocus
                      ? "ring-2 ring-inset ring-violet-300 bg-violet-500/10"
                      : isFocused
                        ? "ring-1 ring-inset ring-violet-400/30"
                        : ""
                  }`}
                >
                  {/* The card holds filter, retry and checkbox controls, so it cannot be one
                      button itself; this button's click bubbles to the card's handler. */}
                  <button
                    type="button"
                    data-run-select
                    aria-pressed={isActive}
                    aria-label={`Run ${label}`}
                    onFocus={() => {
                      setFocusedRun(r.id);
                      setFocusedColumn("runs");
                    }}
                    className="sr-only"
                  />
                  {!paneOpen && (
                    <label
                      onClick={(e) => e.stopPropagation()}
                      className="-m-2 p-2 shrink-0 cursor-pointer flex items-start"
                      title="select run"
                    >
                      <input
                        type="checkbox"
                        checked={isChecked}
                        onChange={() => toggleChecked(r.id)}
                        aria-label={`Select ${label} for bulk actions`}
                        className="mt-1 cursor-pointer accent-violet-500"
                      />
                    </label>
                  )}
                  <div className="flex-1 min-w-0">
                    <FullRunRow
                      r={r}
                      ctx={filterCtx}
                      compact={paneOpen || paneExpanding}
                      progress={runProgress[r.id]}
                    />
                  </div>
                </div>
              );
            })}
            </div>
            {topLevel.length === 0 && (
              <RunsListPlaceholder
                loading={loadedView !== viewKey}
                failed={!!runsError}
                emptyText={
                  pageRef.kind !== "latest"
                    ? "No runs on this page"
                    : activeCount > 0
                      ? "No matching runs"
                      : "No runs yet"
                }
              />
            )}
            <RunsPager
              compact={paneOpen}
              older={runsPage.older}
              newer={runsPage.newer}
              latest={pageRef.kind === "latest"}
              onPage={goToPage}
              onRefresh={refresh}
            />
          </div>
          </>
          )}
        </div>

        {                             }
        {run && activeDetail && (
          <div
            id="nodes-column"
            className={`pane-scrollbar ${nodesCollapsed ? "w-8" : "w-52"} border-r border-[var(--border)] flex flex-col shrink-0 overflow-y-auto overflow-x-hidden transition-[width] duration-200 motion-reduce:transition-none`}
            tabIndex={0}
            aria-label="Nodes pane"
            data-scrolling={nodesScrollbar.scrolling}
            onScroll={nodesScrollbar.onScroll}
            onTransitionEnd={(event) => {
              if (event.target === event.currentTarget && event.propertyName === "width" && !nodesCollapsed) {
                setNodesFullReady(true);
              }
            }}
          >
            {showNodesRail ? (
              <>
                <div className="h-8 shrink-0 border-b border-[var(--border)]" />
                <RunRail
                  kind="nodes"
                  items={nodes.map((n) => ({
                    id: n.id,
                    label: `${n.id} · ${fmtMs(nodeDuration(n))}`,
                    dotClass: outcomeDot(n.outcome, n.status, reusedNodeIDs?.has(n.id)),
                  }))}
                  selectedID={selectedNode}
                  onSelect={(id) => {
                    setFocusedNode(id);
                    setFocusedColumn("nodes");
                    selectNode(id === selectedNode ? null : id);
                  }}
                />
              </>
            ) : (
            <>
            <div
              onClick={() => {
                setFocusedColumn("nodes");
                setFocusedNode(null);
                selectNode(null);
              }}
              className={`px-3 py-2 border-b border-[var(--border)] flex items-center justify-between text-[10px] font-bold uppercase tracking-wider text-[var(--muted)] cursor-pointer hover:bg-[var(--surface-raised)] transition-colors ${
                focusedColumn === "nodes" && !focusedNode
                  ? "ring-2 ring-inset ring-indigo-300 bg-indigo-500/10"
                  : ""
              }`}
              title="click to deselect node"
            >
              <span>Nodes ({nodes.length})</span>
              {selectedNode && (
                <button
                  onClick={(e) => {
                    e.stopPropagation();
                    selectNode(null);
                  }}
                  className="text-[var(--muted)] hover:text-red-400 normal-case font-normal tracking-normal"
                  title="clear node selection"
                >
                  deselect ×
                </button>
              )}
            </div>
            <NodesList
              nodes={nodes}
              selectedNode={selectedNode}
              selectedStep={selectedStep}
              focusedNode={focusedNode}
              focusedColumnActive={focusedColumn === "nodes"}
              onSelect={(id) => {
                setFocusedNode(id);
                setFocusedColumn("nodes");
                selectNode(id);
              }}
              onSelectStep={(nodeId, stepId) => {
                setFocusedNode(nodeId);
                setFocusedColumn("nodes");
                selectStep(nodeId, stepId);
              }}
              reusedNodeIDs={reusedNodeIDs ?? undefined}
            />
            </>
            )}
          </div>
        )}

        {
                                                                 }
        {!run && selectedRun && missingRun === selectedRun && (
          <div role="alert" className="flex-1 flex flex-col items-center justify-center gap-3 p-8 text-center text-sm">
            <h2 className="font-bold">Run not found</h2>
            <p className="text-[var(--muted)]">
              No run <span className="font-mono">{selectedRun}</span> exists in this team, or you cannot see it.
            </p>
            <button
              type="button"
              onClick={() => selectRun(null)}
              className="text-xs px-3 py-1.5 rounded border border-[var(--border)] text-[var(--foreground)] hover:bg-[var(--surface-raised)]"
            >
              Back to all runs
            </button>
          </div>
        )}
        {run && (
          <div className="flex-1 flex flex-col overflow-hidden">
            <RunDetailPane
              key={run.id}
              run={run}
              nodes={nodes}
              node={node}
              selectedStep={selectedStep}
              showTrigger={showTrigger}
              setShowTrigger={setShowTrigger}
              onSelectNode={selectNode}
              onSelectStep={selectStep}
              tab={tab}
              setTab={setTab}
              onRefresh={() => {
                refresh();
                if (selectedRun) loadDetail(selectedRun);
              }}
              pendingLogFocus={
                pendingLogFocus && pendingLogFocus.nodeID
                  ? pendingLogFocus
                  : null
              }
              onAdoptPendingLogFocus={adoptPendingLogFocus}
              onConsumePendingLogFocus={consumePendingLogFocus}
              reusedNodeIDs={reusedNodeIDs ?? undefined}
              reusedPriorRunID={reusedPriorRunID}
              notices={activeDetail?.notices ?? EMPTY_NOTICES}
              stepsUnavailable={activeDetail?.stepsUnavailable ?? false}
            />
          </div>
        )}
      </div>
    </div>
  );
}

function useClickPopup<T extends HTMLElement>() {
  const [open, setOpen] = useState(false);
  const ref = useRef<T>(null);
  useEffect(() => {
    if (!open) return;
    const onDocClick = (e: MouseEvent) => {
      if (!ref.current || ref.current.contains(e.target as Node)) return;
      e.stopPropagation();
      e.preventDefault();
      setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("click", onDocClick, true);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("click", onDocClick, true);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);
  return { open, setOpen, ref };
}

function RunsPager({
  compact,
  older,
  newer,
  latest,
  onPage,
  onRefresh,
}: {
  compact: boolean;
  older: RunsPageRef | null;
  newer: RunsPageRef | null;
  latest: boolean;
  onPage: (ref: RunsPageRef) => void;
  onRefresh: () => void;
}) {
  if (latest && !older) return null;
  const button =
    "text-[10px] px-2 py-1 rounded border border-[var(--border)] text-[var(--muted)] hover:text-[var(--foreground)] hover:border-[var(--foreground)] disabled:opacity-40 disabled:cursor-not-allowed transition-colors";
  return (
    <nav
      aria-label="Run pages"
      className={`flex ${compact ? "flex-col items-stretch" : "items-center justify-center"} gap-2 px-3 py-3`}
    >
      {!latest && (
        <button type="button" className={button} onClick={() => onPage({ kind: "latest" })}>
          « Newest
        </button>
      )}
      <button
        type="button"
        className={button}
        disabled={!newer}
        onClick={() => newer && onPage(newer)}
      >
        ‹ Newer
      </button>
      <button
        type="button"
        className={button}
        disabled={!older}
        onClick={() => older && onPage(older)}
      >
        Older ›
      </button>
      {!latest && (
        <button type="button" className={button} onClick={onRefresh} title="This page does not update on its own">
          ↻ Refresh
        </button>
      )}
    </nav>
  );
}

function FilterableTimestamp({
  iso,
  field,
  ctx,
  tooltip,
  children,
}: {
  iso: string;
  field: "started" | "finished";
  ctx: FilterCtx;
  tooltip?: string;
  children: React.ReactNode;
}) {
  const { open, setOpen, ref } = useClickPopup<HTMLSpanElement>();
  return (
    <span
      ref={ref}
      className="relative inline-flex items-center"
      onClick={(e) => {
        e.stopPropagation();
        setOpen((o) => !o);
      }}
    >
      <span className="cursor-pointer rounded px-1 -mx-1 transition-colors hover:bg-[var(--surface-raised)] hover:underline hover:decoration-dotted hover:decoration-[var(--muted)] hover:underline-offset-4">
        {tooltip ? <Tooltip content={tooltip}>{children}</Tooltip> : children}
      </span>
      {open && (
        <span className="absolute top-full left-0 mt-1 flex flex-col gap-0.5 z-50 bg-[var(--surface)] border border-[var(--border)] rounded p-1 shadow-lg whitespace-nowrap text-[10px] min-w-[160px]">
          <button
            onClick={(e) => {
              e.stopPropagation();
              ctx.setDateBound(field, "before", iso);
              setOpen(false);
            }}
            className="px-2 py-0.5 rounded text-left hover:bg-[var(--surface-raised)] text-[var(--muted)] hover:text-orange-300"
          >
            + set as &apos;{field} before&apos;
          </button>
          <button
            onClick={(e) => {
              e.stopPropagation();
              ctx.setDateBound(field, "after", iso);
              setOpen(false);
            }}
            className="px-2 py-0.5 rounded text-left hover:bg-[var(--surface-raised)] text-[var(--muted)] hover:text-orange-300"
          >
            + set as &apos;{field} after&apos;
          </button>
          <button
            onClick={(e) => {
              e.stopPropagation();
              navigator.clipboard.writeText(iso);
              setOpen(false);
            }}
            className="px-2 py-0.5 rounded text-left text-[var(--muted)] hover:bg-[var(--surface-raised)] hover:text-[var(--foreground)] border-t border-[var(--border)] mt-0.5 pt-1"
          >
            ⧉ copy
          </button>
        </span>
      )}
    </span>
  );
}


function partitionByGroup(
  nodes: RunNode[],
): { group: string; nodes: RunNode[] }[] {
  const sections: { group: string; nodes: RunNode[] }[] = [];
  const groupSection = new Map<string, number>();
  for (const n of nodes) {
    const g = n.groups?.[0] || "";
    if (g === "") {
      const last = sections[sections.length - 1];
      if (last && last.group === "") {
        last.nodes.push(n);
      } else {
        sections.push({ group: "", nodes: [n] });
      }
      continue;
    }
    let idx = groupSection.get(g);
    if (idx === undefined) {
      idx = sections.length;
      sections.push({ group: g, nodes: [] });
      groupSection.set(g, idx);
    }
    sections[idx].nodes.push(n);
  }
  return sections;
}

function searchFilterValues(raw: string): string[] {
  return raw
    .split(",")
    .map((value) => value.trim())
    .filter(Boolean);
}

const SEARCH_RUNS_PER_REQUEST = 200;
const SEARCH_MATCHES_PER_JOB = 10;

function RunsSearchView({ pivotTabs }: { pivotTabs: React.ReactNode }) {
  const router = useRouter();
  const searchParams = useSearchParams();
  const initialQuery = searchParams.get("gq") || "";
  const requestedSince = searchParams.get("gsince") || "24h";
  const initialSince = ["24h", "168h", "720h", "all"].includes(requestedSince)
    ? requestedSince
    : "24h";
  const initialPipeline = searchParams.get("pipeline") || "";
  const initialStatus = searchParams.get("status") || "";
  const initialBranch = searchParams.get("branch") || "";
  const initialCommit = searchParams.get("commit") || "";
  const [query, setQuery] = useState(initialQuery);
  const [since, setSince] = useState(initialSince);
  const [pipeline, setPipeline] = useState(initialPipeline);
  const [status, setStatus] = useState(initialStatus);
  const [branch, setBranch] = useState(initialBranch);
  const [commit, setCommit] = useState(initialCommit);
  useEffect(() => {
    setQuery(initialQuery);
    setSince(initialSince);
    setPipeline(initialPipeline);
    setStatus(initialStatus);
    setBranch(initialBranch);
    setCommit(initialCommit);
  }, [
    initialQuery,
    initialSince,
    initialPipeline,
    initialStatus,
    initialBranch,
    initialCommit,
  ]);
  const [results, setResults] = useState<RunsGrepMatch[] | null>(null);
  const [runsMap, setRunsMap] = useState<Record<string, Run>>({});
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [runsScanned, setRunsScanned] = useState(0);
  const [matchTotal, setMatchTotal] = useState(0);
  const [skippedLogs, setSkippedLogs] = useState(0);
  const [nextCursor, setNextCursor] = useState<RunsGrepResponse["next_cursor"]>();
  const searchGeneration = useRef(0);
  const runGrep = useCallback(
    async (
      q: string,
      sinceVal: string,
      pipelineVal: string,
      statusVal: string,
      branchVal: string,
      commitVal: string,
      after?: RunsGrepResponse["next_cursor"],
    ) => {
      const generation = ++searchGeneration.current;
      const trimmed = q.trim();
      if (!trimmed) {
        setResults(null);
        setRunsMap({});
        setRunsScanned(0);
        setNextCursor(undefined);
        setError(null);
        setLoading(false);
        return;
      }
      const commits = searchFilterValues(commitVal);
      if (
        commitVal.trim() &&
        (commits.length === 0 ||
          commits.some((prefix) => !/^[0-9a-f]+$/i.test(prefix)))
      ) {
        setError("Commit must be a hexadecimal SHA prefix.");
        setResults(null);
        setRunsMap({});
        setRunsScanned(0);
        setNextCursor(undefined);
        setLoading(false);
        return;
      }
      setLoading(true);
      setError(null);
      if (!after) {
        setResults(null);
        setRunsMap({});
        setRunsScanned(0);
        setNextCursor(undefined);
      }
      try {
        const resp = await searchRunsGrep(trimmed, {
          pipelines: searchFilterValues(pipelineVal),
          statuses: searchFilterValues(statusVal),
          branches: searchFilterValues(branchVal),
          shaPrefixes: commits,
          since: sinceVal === "all" ? undefined : sinceVal,
          limit: SEARCH_RUNS_PER_REQUEST,
          maxMatches: SEARCH_MATCHES_PER_JOB,
          after,
        });
        if (generation !== searchGeneration.current) return;
        setResults((prev) => [...(after ? (prev ?? []) : []), ...(resp.matches ?? [])]);
        setRunsMap((prev) => ({ ...(after ? prev : {}), ...(resp.runs ?? {}) }));
        setRunsScanned((prev) => (after ? prev : 0) + resp.runs_scanned);
        setMatchTotal((prev) => (after ? prev : 0) + resp.total);
        setSkippedLogs((prev) => (after ? prev : 0) + (resp.skipped_logs ?? 0));
        setNextCursor(resp.next_cursor);
      } catch (e) {
        if (generation !== searchGeneration.current) return;
        setError(e instanceof Error ? e.message : String(e));
        // A failed continuation keeps the matches already found and its cursor, so it can be retried.
        if (!after) setResults([]);
      } finally {
        if (generation === searchGeneration.current) setLoading(false);
      }
    },
    [],
  );
  const submit = useCallback(() => {
    const params = new URLSearchParams(searchParams.toString());
    if (query.trim()) params.set("gq", query.trim());
    else params.delete("gq");
    if (since && since !== "24h") params.set("gsince", since);
    else params.delete("gsince");
    for (const [key, value] of [
      ["pipeline", pipeline],
      ["status", status],
      ["branch", branch],
      ["commit", commit],
    ]) {
      if (value.trim()) params.set(key, value.trim());
      else params.delete(key);
    }
    if (params.toString() === searchParams.toString()) {
      runGrep(query, since, pipeline, status, branch, commit);
      return;
    }
    router.replace(`/runs?${params.toString()}`, { scroll: false });
  }, [
    query,
    since,
    pipeline,
    status,
    branch,
    commit,
    searchParams,
    router,
    runGrep,
  ]);
  useEffect(() => {
    runGrep(
      initialQuery,
      initialSince,
      initialPipeline,
      initialStatus,
      initialBranch,
      initialCommit,
    );
  }, [
    runGrep,
    initialQuery,
    initialSince,
    initialPipeline,
    initialStatus,
    initialBranch,
    initialCommit,
  ]);
  const onResultClick = (m: RunsGrepMatch) => {
    if (typeof window !== "undefined") {
      sessionStorage.setItem(
        "sparkwing.searchResultFocus",
        JSON.stringify({
          nodeID: m.node_id,
          stepID: m.step_id ?? null,
          line: m.line,
        }),
      );
    }
    const params = new URLSearchParams(searchParams.toString());
    params.delete("view");
    params.set("run", m.run_id);
    params.set("node", m.node_id);
    router.push(`/runs?${params.toString()}`);
  };
  const searchOlder = () =>
    runGrep(
      initialQuery,
      initialSince,
      initialPipeline,
      initialStatus,
      initialBranch,
      initialCommit,
      nextCursor,
    );
  const olderButton = nextCursor && !loading && (
    <button
      type="button"
      onClick={searchOlder}
      className="mt-3 text-[10px] px-2 py-1 rounded border border-fuchsia-400/60 text-fuchsia-300 hover:bg-fuchsia-500/10 transition-colors"
    >
      Search older runs
    </button>
  );
  const scannedNote = `searched ${runsScanned} run${runsScanned === 1 ? "" : "s"}${nextCursor ? "; older runs not searched yet" : ", every matching run"}`;
  const skippedNote = skippedLogs > 0 && (
    <div role="status" className="text-[var(--warning)]">
      {skippedLogsNote(skippedLogs)}, so matches may be missing.
    </div>
  );
  const visibleResults = results;
  const byRun = new Map<string, RunsGrepMatch[]>();
  const runOrder: string[] = [];
  for (const m of visibleResults ?? []) {
    if (!byRun.has(m.run_id)) {
      byRun.set(m.run_id, []);
      runOrder.push(m.run_id);
    }
    byRun.get(m.run_id)!.push(m);
  }
  return (
    <div className="flex flex-col flex-1 overflow-hidden">
      <div className="border-b border-[var(--border)] flex items-center bg-[var(--surface)] shrink-0">
        {pivotTabs}
      </div>
      <div className="flex flex-wrap items-center gap-2 px-4 py-2 border-b border-[var(--border)] bg-[var(--surface)] shrink-0">
        {([
          ["Pipeline", pipeline, setPipeline],
          ["Status", status, setStatus],
          ["Branch", branch, setBranch],
          ["Commit", commit, setCommit],
        ] as const).map(([label, value, setValue]) => (
          <label key={label} className="flex items-center gap-1 text-[10px] text-[var(--muted)]">
            {label}
            <input
              type="text"
              aria-label={label}
              value={value}
              onChange={(event) => setValue(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") {
                  event.preventDefault();
                  submit();
                }
              }}
              placeholder={label === "Commit" ? "SHA prefix" : label.toLowerCase()}
              className="w-28 text-xs font-mono px-1.5 py-1 rounded bg-[var(--background)] border border-[var(--border)] focus:border-[var(--accent)] outline-none text-[var(--foreground)]"
            />
          </label>
        ))}
        <span className="text-[10px] text-[var(--muted)]">Separate multiple values with commas.</span>
      </div>
      <div className="flex items-center gap-3 px-4 py-2 border-b border-[var(--border)] bg-[var(--surface)] shrink-0">
        <span className="text-fuchsia-300 font-mono text-xs">⌕ search</span>
        <input
          autoFocus
          type="text"
          aria-label="Log text"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              submit();
            }
          }}
          placeholder="Substring in job logs"
          className="flex-1 text-xs font-mono px-2 py-1 rounded bg-[#0d1117] border border-[var(--border)] focus:border-[var(--accent)] outline-none text-[#c9d1d9] placeholder:text-[var(--muted)]"
        />
        <label className="flex items-center gap-1 text-[10px] text-[var(--muted)]">
          Since
          <select
            aria-label="Since"
            value={since}
            onChange={(e) => setSince(e.target.value)}
            className="text-xs font-mono px-1.5 py-1 rounded bg-[var(--background)] border border-[var(--border)] focus:border-[var(--accent)] outline-none text-[var(--foreground)]"
          >
            <option value="24h">24 hours</option>
            <option value="168h">7 days</option>
            <option value="720h">30 days</option>
            <option value="all">All time</option>
          </select>
        </label>
        <button
          onClick={submit}
          disabled={loading || !query.trim()}
          className="text-[10px] px-2 py-1 rounded border border-fuchsia-400/60 text-fuchsia-300 hover:bg-fuchsia-500/10 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
        >
          {loading ? "searching…" : "search"}
        </button>
      </div>
      <div className="flex-1 overflow-y-auto px-4 py-3">
        {/^(success|succeeded|failed|failure|cancelled|canceled)$/i.test(query.trim()) && (
          <div className="text-xs text-[var(--muted)] mb-3">
            Search scans log text. Use Status to choose runs by outcome.
          </div>
        )}
        {error && (
          <div className="text-xs font-mono text-red-400 mb-3">
            error: {error}
            {(visibleResults ?? []).length === 0 && <div>{olderButton}</div>}
          </div>
        )}
        {visibleResults === null && !loading && !error && (
          <div className="text-xs text-[var(--muted)] space-y-1">
            <div>Searches job logs of matching runs, newest first, {SEARCH_RUNS_PER_REQUEST} runs at a time.</div>
            <div>Choose All time to include older runs.</div>
          </div>
        )}
        {visibleResults !== null && visibleResults.length === 0 && !loading && !error && (
          <div className="text-xs text-[var(--muted)]">
            no matches; {scannedNote}
            {skippedNote}
            <div>{olderButton}</div>
          </div>
        )}
        {visibleResults !== null && visibleResults.length > 0 && (
          <>
            <div className="text-[10px] text-[var(--muted)] font-mono mb-2">
              {visibleResults.length} match{visibleResults.length === 1 ? "" : "es"} across{" "}
              {byRun.size} run{byRun.size === 1 ? "" : "s"}
              {matchTotal > visibleResults.length && ` (the first ${SEARCH_MATCHES_PER_JOB} of each job; ${matchTotal} in all)`}; {scannedNote}
              {skippedNote}
            </div>
            <div className="flex flex-col gap-3">
              {runOrder.map((runID) => {
                const ms = byRun.get(runID) ?? [];
                const meta = runsMap[runID];
                return (
                  <div
                    key={runID}
                    className="border border-[var(--border)] rounded bg-[#0d1117]"
                  >
                    <div className="px-3 py-2 border-b border-[var(--border)] flex items-start gap-3">
                      <div className="flex-1 min-w-0">
                        {meta ? (
                          <div className="flex flex-wrap gap-x-2 gap-y-1 text-xs font-mono">
                            <span className="text-[var(--accent)]">{runID}</span>
                            <span>{meta.pipeline}</span>
                            <span>{meta.status}</span>
                            {meta.git_branch && <span>{meta.git_branch}</span>}
                            {meta.git_sha && <span>{meta.git_sha.slice(0, 7)}</span>}
                          </div>
                        ) : (
                          <span className="font-mono text-xs text-[var(--accent)]">
                            {runID}
                          </span>
                        )}
                      </div>
                      <span className="font-mono text-[10px] text-[var(--muted)] shrink-0 pt-0.5">
                        {ms.length} match{ms.length === 1 ? "" : "es"}
                      </span>
                    </div>
                    <div className="divide-y divide-[var(--border)]">
                      {ms.map((m, i) => (
                        <div
                          key={i}
                          onClick={() => onResultClick(m)}
                          className="px-3 py-1 cursor-pointer hover:bg-[#1e293b] transition-colors flex items-baseline gap-2 text-[11px] font-mono"
                        >
                          <span
                            className="text-cyan-300 shrink-0"
                            title={`Node: ${m.node_id}`}
                          >
                            {m.node_id}
                          </span>
                          {m.step_id && (
                            <>
                              <span
                                className="text-[var(--muted)] shrink-0"
                                aria-hidden
                              >
                                ›
                              </span>
                              <span
                                className="text-violet-300 shrink-0"
                                title={`Step: ${m.step_id}`}
                              >
                                {m.step_id}
                              </span>
                            </>
                          )}
                          <span
                            className="text-[var(--muted)] shrink-0"
                            aria-hidden
                          >
                            ›
                          </span>
                          <span className="text-[var(--muted)] shrink-0 text-[10px]">
                            L{m.line}
                          </span>
                          <span className="text-[#c9d1d9] truncate flex-1">
                            {m.content}
                          </span>
                        </div>
                      ))}
                    </div>
                  </div>
                );
              })}
            </div>
            {olderButton}
          </>
        )}
      </div>
    </div>
  );
}

function NodesList({
  nodes,
  selectedNode,
  selectedStep,
  focusedNode,
  focusedColumnActive,
  onSelect,
  onSelectStep,
  reusedNodeIDs,
}: {
  nodes: RunNode[];
  selectedNode: string | null;
  selectedStep: string | null;
  focusedNode?: string | null;
  focusedColumnActive?: boolean;
  onSelect: (id: string | null) => void;
  onSelectStep: (nodeId: string, stepId: string | null) => void;
  reusedNodeIDs?: Set<string>;
}) {
  const groups = partitionByGroup(nodes);
  const [collapsedGroups, setCollapsedGroups] = useState<Set<string>>(
    new Set(),
  );
  const toggle = (g: string) =>
    setCollapsedGroups((prev) => {
      const next = new Set(prev);
      if (next.has(g)) next.delete(g);
      else next.add(g);
      return next;
    });
  const [expandedNodes, setExpandedNodes] = useState<Set<string>>(new Set());
  const toggleNode = (id: string) =>
    setExpandedNodes((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  useEffect(() => {
    if (!selectedStep || !selectedNode) return;
    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      setExpandedNodes((prev) => {
        if (prev.has(selectedNode)) return prev;
        const next = new Set(prev);
        next.add(selectedNode);
        return next;
      });
    });
    return () => {
      cancelled = true;
    };
  }, [selectedStep, selectedNode]);

  return (
    <>
      {groups.map(({ group, nodes: children }) => {
        if (!group) {
          return children.map((n) => (
            <NodeRow
              key={n.id}
              n={n}
              selected={selectedNode === n.id}
              selectedStep={selectedNode === n.id ? selectedStep : null}
              focused={focusedNode === n.id}
              focusedColumnActive={focusedColumnActive}
              expanded={expandedNodes.has(n.id)}
              onToggleExpand={() => toggleNode(n.id)}
              onSelect={onSelect}
              onSelectStep={onSelectStep}
              reused={reusedNodeIDs?.has(n.id)}
            />
          ));
        }
        const agg = groupStatus(children);
        const collapsed = collapsedGroups.has(group);
        const accent = groupAccentClass(group);
        return (
          <div key={group} className="relative">
            <GroupHeader
              name={group}
              agg={agg}
              count={children.length}
              collapsed={collapsed}
              onToggle={() => toggle(group)}
              accentClass={accent}
            />
            {!collapsed && (
              <div className="relative">
                <span
                  className={`absolute left-0 top-0 bottom-0 w-0.5 ${accent}`}
                />
                {children.map((n) => (
                  <NodeRow
                    key={n.id}
                    n={n}
                    selected={selectedNode === n.id}
                    selectedStep={selectedNode === n.id ? selectedStep : null}
                    focused={focusedNode === n.id}
                    focusedColumnActive={focusedColumnActive}
                    expanded={expandedNodes.has(n.id)}
                    onToggleExpand={() => toggleNode(n.id)}
                    onSelect={onSelect}
                    onSelectStep={onSelectStep}
                    reused={reusedNodeIDs?.has(n.id)}
                  />
                ))}
              </div>
            )}
          </div>
        );
      })}
    </>
  );
}

function groupAccentClass(name: string): string {
  const palette = [
    "bg-cyan-400/70",
    "bg-amber-400/70",
    "bg-pink-400/70",
    "bg-emerald-400/70",
    "bg-violet-400/70",
    "bg-sky-400/70",
  ];
  let h = 0;
  for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) | 0;
  return palette[Math.abs(h) % palette.length];
}

function GroupHeader({
  name,
  agg,
  count,
  collapsed,
  onToggle,
  accentClass,
}: {
  name: string;
  agg: string;
  count: number;
  collapsed: boolean;
  onToggle: () => void;
  accentClass?: string;
}) {
  return (
    <button
      onClick={onToggle}
      className="relative w-full flex items-center gap-2 px-3 py-2 border-b border-[var(--border)] text-left hover:bg-[var(--surface-raised)] transition-colors"
    >
      {accentClass && (
        <span
          className={`absolute left-0 top-0 bottom-0 w-0.5 ${accentClass}`}
        />
      )}
      <span className="w-3 text-center text-[var(--muted)] text-[10px]">
        {collapsed ? "▸" : "▾"}
      </span>
      <Tooltip content={`${agg.replaceAll("_", " ")} (${count} node${count === 1 ? "" : "s"})`}>
        <span className={`w-2 h-2 rounded-full shrink-0 ${statusDot(agg)}`} />
      </Tooltip>
      <span className="text-xs text-[var(--foreground)] truncate font-semibold">
        {name}
      </span>
      <span className="ml-auto shrink-0">
        <Tooltip content={`${count} node${count === 1 ? "" : "s"} in group`}>
          <span className="text-[10px] font-mono text-[var(--muted)]">
            {count}
          </span>
        </Tooltip>
      </span>
    </button>
  );
}

// The node list's bar stretches to the row, so it lays out against a
// nominal width close to a typical row.
const NODE_ROW_BAR_UNITS = 200;

function NodeRow({
  n,
  selected,
  selectedStep,
  focused,
  focusedColumnActive,
  indent,
  expanded,
  onToggleExpand,
  onSelect,
  onSelectStep,
  reused,
}: {
  n: RunNode;
  selected: boolean;
  selectedStep?: string | null;
  focused?: boolean;
  focusedColumnActive?: boolean;
  indent?: boolean;
  expanded?: boolean;
  onToggleExpand?: () => void;
  onSelect: (id: string | null) => void;
  onSelectStep?: (nodeId: string, stepId: string | null) => void;
  reused?: boolean;
}) {
  const statusLabel = reused ? "reused" : n.outcome || n.status;
  const steps = n.work?.steps ?? [];
  const hasSteps = steps.length > 0;
  return (
    <>
      <div
        data-node-id={n.id}
        className={`relative ${indent ? "pl-4 pr-2" : "px-2"} py-1.5 border-b border-[var(--border)] border-l-4 cursor-pointer hover:bg-[var(--surface-raised)] transition-colors ${
          selected
            ? "bg-violet-500/15 border-l-violet-400"
            : "border-l-transparent"
        } ${
          focused && focusedColumnActive
            ? "ring-2 ring-inset ring-indigo-300 bg-indigo-500/10"
            : focused
              ? "ring-1 ring-inset ring-indigo-400/30"
              : ""
        }`}
        onClick={() => onSelect(selected ? null : n.id)}
        title={`${n.id} · ${statusLabel}${nodeDuration(n) ? ` · ${fmtMs(nodeDuration(n))}` : ""}`}
      >
        <div className="flex items-center gap-1.5">
          {hasSteps ? (
            <button
              onClick={(e) => {
                e.stopPropagation();
                onToggleExpand?.();
              }}
              className="w-3 text-center text-[10px] text-[var(--muted)] hover:text-[var(--foreground)] shrink-0"
              title={expanded ? "collapse steps" : "expand steps"}
            >
              {expanded ? "▾" : "▸"}
            </button>
          ) : (
            <span className="w-3 shrink-0" />
          )}
          <span
            className={`w-2 h-2 rounded-full shrink-0 ${outcomeDot(n.outcome, n.status, reused)}`}
            title={reused ? "Reused from prior attempt" : undefined}
          />
          <ExecutionBadge node={n} />
          <span className="text-[11px] truncate flex-1 min-w-0" title={n.id}>{n.id}</span>
          {(() => {
            const annos = collectNodeAnnotations(n);
            if (annos.length === 0) return null;
            return (
              <span
                className="text-[10px] font-mono text-cyan-300 shrink-0"
                title={`${annos.length} annotation${annos.length === 1 ? "" : "s"}:\n${annos.map((a) => (a.stepID ? `${a.stepID} › ${a.text}` : a.text)).join("\n")}`}
              >
                {annos.length}
              </span>
            );
          })()}
          {nodeDuration(n) > 0 && (
            <span className="text-[10px] font-mono text-[var(--muted)] shrink-0 tabular-nums">
              {fmtMs(nodeDuration(n))}
            </span>
          )}
        </div>
        {hasSteps && (
          <svg
            className={`absolute ${indent ? "left-4" : "left-2"} right-2 bottom-0.5 h-[2px] pointer-events-none`}
            viewBox={`0 0 ${NODE_ROW_BAR_UNITS} 2`}
            preserveAspectRatio="none"
          >
            <StepProgressBar
              steps={steps}
              x={0}
              y={0}
              width={NODE_ROW_BAR_UNITS}
              height={2}
            />
          </svg>
        )}
      </div>
      {hasSteps && expanded && (
        <div className="bg-[#0a0f17]">
          {steps.map((s) => (
            <StepRow
              key={s.id}
              s={s}
              selected={selectedStep === s.id}
              onClick={() => {
                const isSel = selectedStep === s.id;
                if (onSelectStep) onSelectStep(n.id, isSel ? null : s.id);
                else onSelect(n.id);
              }}
            />
          ))}
        </div>
      )}
    </>
  );
}

function StepRow({
  s,
  selected,
  onClick,
}: {
  s: NodeWorkStep;
  selected?: boolean;
  onClick: () => void;
}) {
  const status = s.status;
  const now = useCurrentTime(status === "running");
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (selected) {
      ref.current?.scrollIntoView({ block: "nearest", behavior: "smooth" });
    }
  }, [selected]);
  const label = s.id.length > 22 ? s.id.slice(0, 21) + "…" : s.id;
  const dot =
    status === "passed"
      ? "bg-green-400"
      : status === "failed"
        ? "bg-red-400"
        : status === "cancelled"
          ? "bg-amber-400"
          : status === "running"
            ? "bg-indigo-400 animate-pulse"
            : status === "skipped"
              ? "bg-slate-400"
              : "bg-slate-600";
  let durMs = s.duration_ms ?? 0;
  if (!durMs && status === "running" && hasTimestamp(s.started_at)) {
    durMs = Math.max(0, now - new Date(s.started_at).getTime());
  }
  return (
    <div
      ref={ref}
      className={`pl-9 pr-2 py-1 border-b border-[var(--border)]/60 cursor-pointer hover:bg-[var(--surface-raised)] transition-colors ${selected ? "bg-amber-400/10 border-l-2 border-l-amber-400" : ""}`}
      onClick={onClick}
      title={`${s.id}${status ? ` · ${status}` : ""}${durMs ? ` · ${fmtMs(durMs)}` : ""}`}
    >
      <div className="flex items-center gap-1.5">
        <span className={`w-1.5 h-1.5 rounded-full shrink-0 ${dot}`} />
        <span className="text-[10.5px] truncate flex-1 min-w-0 text-[var(--muted)]">
          {label}
        </span>
        {(s.annotations?.length ?? 0) > 0 && (
          <span
            className="text-[10px] font-mono text-cyan-300 shrink-0"
            title={`${s.annotations!.length} annotation${s.annotations!.length === 1 ? "" : "s"}`}
          >
            {s.annotations!.length}
          </span>
        )}
        {durMs > 0 && (
          <span className="text-[10px] font-mono text-[var(--muted)] shrink-0 tabular-nums">
            {fmtMs(durMs)}
          </span>
        )}
      </div>
    </div>
  );
}


const SELECT_RUN_EVENT = "sparkwing:select-run";

const FullRunRow = memo(function FullRunRow({
  r,
  ctx,
  compact = false,
  progress,
}: {
  r: Run;
  ctx: FilterCtx;
  compact?: boolean;
  progress?: { done: number; total: number };
}) {
  const now = useCurrentTime(!r.finished_at);
  if (compact) {
    return <CompactFullRunRow r={r} ctx={ctx} progress={progress} now={now} />;
  }
  const started = runStartedAt(r);
  const timestamp = runTimestamp(r) ?? "";
  const elapsedMs = runElapsedMs(r, now) ?? 0;
  const sinceTs = hasTimestamp(r.finished_at) ? r.finished_at : timestamp;
  const repo = repoLabel(r);
  const sha7 = r.git_sha ? r.git_sha.slice(0, 7) : "";
  const hasSummary = Boolean(r.error || (r.annotation_count && r.top_annotation));

  const meta = (
    <div className="min-w-0 flex flex-col gap-0.5 text-[11px]">
      <div className="flex flex-wrap lg:flex-nowrap items-center gap-x-2 gap-y-0.5 min-w-0 overflow-hidden lg:whitespace-nowrap">
        <FilterableValue
          facet="status"
          value={r.status}
          ctx={ctx}
          tooltip={`Status: ${r.status === "dry_run" ? "dry run" : r.status}`}
        >
          <span
            className={`inline-block align-middle w-2.5 h-2.5 rounded-full shrink-0 ${statusDot(r.status)}`}
          />
          {r.status === "dry_run" && <StatusLabel status={r.status} />}
        </FilterableValue>
        <FilterableValue
          facet="repo"
          value={repo}
          ctx={ctx}
          tooltip={`Repo: ${repo}`}
          className="min-w-0"
        >
          <span className="block min-w-0 wrap-anywhere lg:truncate text-cyan-400/70">{repo}</span>
        </FilterableValue>
        <span className="text-[var(--muted)] shrink-0">/</span>
        <FilterableValue
          facet="pipeline"
          value={r.pipeline}
          ctx={ctx}
          tooltip={`Pipeline: ${r.pipeline}`}
          className="min-w-0"
        >
          <span className="block min-w-0 wrap-anywhere lg:truncate font-medium text-violet-300">
            {r.pipeline}
          </span>
        </FilterableValue>
        {r.git_branch && (
          <FilterableValue
            facet="branch"
            value={r.git_branch}
            ctx={ctx}
            tooltip={`Branch: ${r.git_branch}`}
            className="min-w-0"
          >
            <span className="block min-w-0 wrap-anywhere lg:truncate text-amber-400/70">
              ⎇ {r.git_branch}
            </span>
          </FilterableValue>
        )}
        <span className="hidden lg:contents">
          {sha7 && (
            <FilterableValue
              facet="commit"
              value={sha7}
              ctx={ctx}
              tooltip={`Commit: ${sha7}`}
            >
              <span className="font-mono text-[var(--muted)] shrink-0">
                {sha7}
              </span>
            </FilterableValue>
          )}
          {r.trigger_source && (
            <FilterableValue
              facet="trigger"
              value={r.trigger_source}
              ctx={ctx}
              tooltip={`Trigger: ${r.trigger_source}`}
              className="min-w-0"
            >
              <span className="block min-w-0 truncate font-mono text-[10px] text-[var(--muted)]">
                {r.trigger_source}
              </span>
            </FilterableValue>
          )}
          <RunRequester requester={r.trigger_user} agent={r.agent} className="shrink" />
        </span>
        {(r.retry_of || r.retried_as) && (
          <AttemptsDropdown currentRunID={r.id} dense />
        )}
      </div>
      <div className="flex items-center gap-1.5 font-mono tabular-nums text-[var(--muted)] min-w-0 overflow-hidden whitespace-nowrap">
        {!started && (
          <span className="shrink-0">Not started · Queued {fmtDateTime(timestamp)}</span>
        )}
        {started && (
          <>
            {fmtDatePrefix(r.started_at) && (
              <span className="text-[var(--foreground)] shrink-0">
                {fmtDatePrefix(r.started_at)}
              </span>
            )}
            <FilterableTimestamp
              iso={r.started_at}
              field="started"
              ctx={ctx}
              tooltip={`Started ${fmtFullDate(r.started_at)}`}
            >
              <span className="text-[var(--foreground)] shrink-0">
                {fmtClock(r.started_at)}
              </span>
            </FilterableTimestamp>
            <span className="shrink-0">→</span>
            {r.finished_at ? (
              <>
                {fmtDatePrefix(r.finished_at) &&
                  fmtDatePrefix(r.finished_at) !== fmtDatePrefix(r.started_at) && (
                    <span className="text-[var(--foreground)] shrink-0">
                      {fmtDatePrefix(r.finished_at)}
                    </span>
                  )}
                <FilterableTimestamp
                  iso={r.finished_at}
                  field="finished"
                  ctx={ctx}
                  tooltip={`Finished ${fmtFullDate(r.finished_at!)}`}
                >
                  <span className="text-[var(--foreground)] shrink-0">
                    {fmtClock(r.finished_at)}
                  </span>
                </FilterableTimestamp>
              </>
            ) : (
              <Tooltip content="Finished">
                <span className="text-[var(--foreground)] shrink-0">--</span>
              </Tooltip>
            )}
          </>
        )}
        {elapsedMs > 0 && (
          <Tooltip content="Duration">
            <span className="shrink-0">({fmtMs(elapsedMs)})</span>
          </Tooltip>
        )}
        <Tooltip content={fmtFullDate(sinceTs)}>
          <span className="shrink-0">· {fmtAgo(sinceTs)}</span>
        </Tooltip>
      </div>
    </div>
  );

  return (
    <div className={`grid grid-cols-1 ${hasSummary ? "lg:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]" : ""} gap-x-3 gap-y-0.5 items-start min-w-0 overflow-hidden`}>
      {meta}
      {hasSummary && <div className={`min-w-0 text-[11px] font-mono ${r.error ? "" : "hidden lg:block"}`}>
        {r.error?.startsWith("run did not start: out of credits:") && (
          <RetryButton
            runId={r.id}
            onDone={() => window.dispatchEvent(new CustomEvent("sparkwing:runs-changed"))}
            runNow
          />
        )}
        {r.error ? (
          <Tooltip
            content={
              <span className="whitespace-pre-wrap break-words">{r.error}</span>
            }
          >
            <div className="text-red-400 truncate">
              error: {r.error}
            </div>
          </Tooltip>
        ) : r.annotation_count && r.top_annotation ? (
          <Tooltip
            content={
              <ul className="font-mono whitespace-pre-wrap break-words space-y-0.5">
                {(r.annotations && r.annotations.length > 0
                  ? r.annotations
                  : [r.top_annotation]
                ).map((a, i) => (
                  <li key={i}>› {a}</li>
                ))}
              </ul>
            }
          >
            <div className="text-cyan-300/90 truncate">
              {(r.annotations && r.annotations.length > 0
                ? r.annotations
                : [r.top_annotation]
              ).map((a, i) => (
                <span key={i}>
                  {i > 0 && <span className="text-[var(--muted)] mx-1">·</span>}
                  <span>› {a}</span>
                </span>
              ))}
            </div>
          </Tooltip>
        ) : null}
      </div>}
    </div>
  );
});

const CompactFullRunRow = memo(function CompactFullRunRow({
  r,
  ctx,
  progress,
  now,
}: {
  r: Run;
  ctx: FilterCtx;
  progress?: { done: number; total: number };
  now: number;
}) {
  const started = runStartedAt(r);
  const timestamp = runTimestamp(r) ?? "";
  const elapsedMs = runElapsedMs(r, now) ?? 0;
  const sinceTs = hasTimestamp(r.finished_at) ? r.finished_at : timestamp;
  const repo = repoLabel(r);
  const sha7 = r.git_sha ? r.git_sha.slice(0, 7) : "";

  const styleFor = (facet: FilterFacet, value: string) => {
    if (ctx.isIncluded(facet, value))
      return "underline decoration-dotted decoration-2 decoration-current underline-offset-4";
    if (ctx.isExcluded(facet, value))
      return "line-through decoration-red-400 opacity-70";
    return "";
  };

  const fullTitle = `${r.status === "dry_run" ? "DRY RUN" : r.status.toUpperCase()} · ${repo}/${r.pipeline}${r.git_branch ? ` · ⎇ ${r.git_branch}` : ""}${sha7 ? ` · ${sha7}` : ""}${r.trigger_source ? ` · trigger: ${r.trigger_source}` : ""}${r.trigger_user ? ` · by ${r.trigger_user}` : ""}${r.agent ? ` · via agent ${r.agent}` : ""}\n${started ? `Started ${fmtFullDate(started)}` : `Not started · Queued ${fmtFullDate(timestamp)}`}${r.finished_at ? ` · Finished ${fmtFullDate(r.finished_at)}` : ""}`;
  const datePrefix = fmtDatePrefix(timestamp);
  const [repoShort, pipelineShort, branchShort] = waterFill(
    [repo, r.pipeline, r.git_branch || ""],
    24,
  );
  return (
    <Tooltip
      content={
        <span className="whitespace-pre-wrap font-mono">{fullTitle}</span>
      }
    >
      <div className="min-w-0 flex flex-col gap-0.5 text-[11px]">
        <div className="flex items-center gap-1 min-w-0 overflow-hidden whitespace-nowrap">
          <span
            className={`inline-block align-middle w-2.5 h-2.5 rounded-full shrink-0 ${statusDot(r.status)} ${styleFor("status", r.status)}`}
          />
          {r.status === "dry_run" && <StatusLabel status={r.status} />}
          <span
            className={`text-cyan-400/70 min-w-0 truncate ${styleFor("repo", repo)}`}
          >
            {repoShort}
          </span>
          <span className="text-[var(--muted)] shrink-0">/</span>
          <span
            className={`font-medium text-violet-300 min-w-0 truncate ${styleFor("pipeline", r.pipeline)}`}
          >
            {pipelineShort}
          </span>
          {branchShort && (
            <>
              <span className="text-[var(--muted)] shrink-0">/</span>
              <span
                className={`text-amber-400/70 min-w-0 truncate ${styleFor("branch", r.git_branch!)}`}
              >
                {branchShort}
              </span>
            </>
          )}
          {r.error?.startsWith("run did not start: out of credits:") && (
            <RetryButton
              runId={r.id}
              onDone={() => window.dispatchEvent(new CustomEvent("sparkwing:runs-changed"))}
              runNow
            />
          )}
          <RunRequester requester={r.trigger_user} agent={r.agent} className="shrink" />
          {(r.retry_of || r.retried_as) && (
            <AttemptsDropdown currentRunID={r.id} dense />
          )}
        </div>
        <div className="flex items-center gap-1.5 font-mono tabular-nums text-[var(--muted)] min-w-0 overflow-hidden whitespace-nowrap">
          {r.trigger_source ? (
            <span className="text-[10px] text-[var(--muted)] shrink-0 w-2.5 text-center uppercase">
              {r.trigger_source.charAt(0)}
            </span>
          ) : (
            <span className="w-2.5 shrink-0" />
          )}
          {!started && <span className="shrink-0">Not started · Queued</span>}
          {datePrefix && (
            <span className="text-[var(--foreground)] shrink-0">
              {datePrefix}
            </span>
          )}
          <span className="text-[var(--foreground)] shrink-0">
            {fmtClock(timestamp)}
          </span>
          {elapsedMs > 0 && (
            <span className="shrink-0">({fmtMsCompact(elapsedMs)})</span>
          )}
          {progress && r.status === "running" && (
            <span className="shrink-0 text-indigo-300">
              {progress.done}/{progress.total}
            </span>
          )}
          <span className="shrink-0">{fmtAgoShort(sinceTs)}</span>
        </div>
      </div>
    </Tooltip>
  );
});


type TabKey = "logs" | "resources" | "dag" | "timeline" | "summary" | "setup";

interface TabDescriptor {
  key: TabKey;
  label: string;
  count?: string;
  visible: boolean;
}

function buildVisibleTabs(
  nodes: RunNode[],
  findCounts?: Partial<Record<TabKey, number>> | null,
): TabDescriptor[] {
  const formatCount = (key: TabKey, fallback: string | undefined) => {
    if (!findCounts) return fallback;
    const n = findCounts[key];
    if (n == null) return fallback;
    return n > 0 ? `${n}` : "0";
  };
  return (
    [
      {
        key: "summary" as const,
        label: "Summary",
        count: formatCount("summary", undefined),
        visible: true,
      },
      {
        key: "setup" as const,
        label: "Setup",
        count: formatCount("setup", undefined),
        visible: true,
      },
      {
        key: "dag" as const,
        label: "DAG",
        count: formatCount("dag", nodes.length ? `${nodes.length}` : undefined),
        visible: true,
      },
      {
        key: "logs" as const,
        label: "Logs",
        count: formatCount("logs", undefined),
        visible: true,
      },
      {
        key: "timeline" as const,
        label: "Timeline",
        count: formatCount("timeline", undefined),
        visible: nodes.length > 0,
      },
      {
        key: "resources" as const,
        label: "Resources",
        count: formatCount("resources", undefined),
        visible: true,
      },
    ] as TabDescriptor[]
  ).filter((t) => t.visible);
}

function RunDetailPane({
  run,
  nodes,
  node,
  selectedStep,
  showTrigger,
  setShowTrigger,
  onSelectNode,
  onSelectStep,
  onRefresh,
  tab,
  setTab,
  pendingLogFocus,
  onAdoptPendingLogFocus,
  onConsumePendingLogFocus,
  reusedNodeIDs,
  reusedPriorRunID,
  notices,
  stepsUnavailable,
}: {
  run: Run;
  nodes: RunNode[];
  node: RunNode | null;
  selectedStep: string | null;
  showTrigger: boolean;
  setShowTrigger: (v: boolean) => void;
  onSelectNode: (id: string | null) => void;
  onSelectStep: (nodeId: string, stepId: string | null) => void;
  onRefresh: () => void;
  tab: TabKey;
  setTab: (k: TabKey) => void;
  pendingLogFocus?: {
    nodeID: string;
    stepID: string | null;
    line: number;
  } | null;
  onAdoptPendingLogFocus?: (focus: {
    nodeID: string;
    stepID: string | null;
  }) => void;
  onConsumePendingLogFocus?: () => void;
  reusedNodeIDs?: Set<string>;
  reusedPriorRunID?: string | null;
  notices: Notice[];
  stepsUnavailable: boolean;
}) {
  const selected = node;
  const runIsActive = ["pending", "queued", "running"].includes(run.status);
  const [findQuery, setFindQuery] = useState("");
  const [findCursor, setFindCursor] = useState(0);
  const [findLogResults, setFindLogResults] = useState<RunLogMatch[]>([]);
  const [findLogTotal, setFindLogTotal] = useState(0);
  const [findLogSearching, setFindLogSearching] = useState(false);
  const [findLogSkipped, setFindLogSkipped] = useState(0);
  const [findLogError, setFindLogError] = useState<string | null>(null);
  useEffect(() => {
    const q = findQuery.trim();
    let cancelled = false;
    if (q === "") {
      queueMicrotask(() => {
        if (cancelled) return;
        setFindLogResults([]);
        setFindLogTotal(0);
        setFindLogSkipped(0);
        setFindLogError(null);
        setFindLogSearching(false);
      });
      return () => {
        cancelled = true;
      };
    }
    queueMicrotask(() => {
      if (!cancelled) setFindLogSearching(true);
    });
    const t = setTimeout(async () => {
      let found: RunLogMatch[] = [];
      let total = 0;
      let skipped = 0;
      let failure: string | null = null;
      try {
        const resp = await searchRunLogs(run.id, q, 500);
        found = resp.results || [];
        total = resp.total || 0;
        skipped = resp.skipped_logs ?? 0;
      } catch (e) {
        failure = e instanceof Error ? e.message : String(e);
      }
      if (cancelled) return;
      setFindLogResults(found);
      setFindLogTotal(total);
      setFindLogSkipped(skipped);
      setFindLogError(failure);
      setFindLogSearching(false);
    }, 250);
    return () => {
      cancelled = true;
      clearTimeout(t);
    };
  }, [findQuery, run.id]);
  type FindHit =
    | { kind: "node"; nodeID: string }
    | { kind: "node-err"; nodeID: string }
    | { kind: "node-anno"; nodeID: string; annoIdx: number }
    | { kind: "step"; nodeID: string; stepID: string }
    | { kind: "step-anno"; nodeID: string; stepID: string; annoIdx: number };
  const findStructuredHits = useMemo<FindHit[]>(() => {
    const q = findQuery.trim().toLowerCase();
    if (!q) return [];
    const has = (s: string | undefined | null) =>
      !!s && s.toLowerCase().includes(q);
    const out: FindHit[] = [];
    for (const n of nodes) {
      if (has(n.id) || (n.groups ?? []).some(has)) {
        out.push({ kind: "node", nodeID: n.id });
      }
      if (has(n.error) || has(n.failure_reason)) {
        out.push({ kind: "node-err", nodeID: n.id });
      }
      const stepTexts = new Set<string>();
      for (const s of n.work?.steps ?? []) {
        for (const a of s.annotations ?? []) stepTexts.add(a);
      }
      (n.annotations ?? []).forEach((a, i) => {
        if (stepTexts.has(a)) return;
        if (has(a)) out.push({ kind: "node-anno", nodeID: n.id, annoIdx: i });
      });
      for (const s of n.work?.steps ?? []) {
        if (has(s.id)) {
          out.push({ kind: "step", nodeID: n.id, stepID: s.id });
        }
        (s.annotations ?? []).forEach((a, i) => {
          if (has(a)) {
            out.push({
              kind: "step-anno",
              nodeID: n.id,
              stepID: s.id,
              annoIdx: i,
            });
          }
        });
      }
    }
    return out;
  }, [findQuery, nodes]);
  const findHitDomKey = (h: FindHit): string => {
    switch (h.kind) {
      case "node":
        return `node::${h.nodeID}`;
      case "node-err":
        return `node-err::${h.nodeID}`;
      case "node-anno":
        return `node-anno::${h.nodeID}::${h.annoIdx}`;
      case "step":
        return `step::${h.nodeID}::${h.stepID}`;
      case "step-anno":
        return `step-anno::${h.nodeID}::${h.stepID}::${h.annoIdx}`;
    }
  };
  const findMatchedNodes = useMemo(() => {
    const set = new Set<string>();
    for (const h of findStructuredHits) {
      if (h.kind === "node") set.add(h.nodeID);
    }
    return set;
  }, [findStructuredHits]);
  const findMatchedErrorNodes = useMemo(() => {
    const set = new Set<string>();
    for (const h of findStructuredHits) {
      if (h.kind === "node-err") set.add(h.nodeID);
    }
    return set;
  }, [findStructuredHits]);
  const findNameHits = useMemo(
    () =>
      findStructuredHits.filter((h) => h.kind === "node" || h.kind === "step"),
    [findStructuredHits],
  );
  const findMatchedNodesByName = useMemo(() => {
    const set = new Set<string>();
    for (const h of findNameHits) set.add(h.nodeID);
    return set;
  }, [findNameHits]);
  const findMatchedStepsByName = useMemo(() => {
    const set = new Set<string>();
    for (const h of findNameHits) {
      if (h.kind === "step") set.add(`${h.nodeID}::${h.stepID}`);
    }
    return set;
  }, [findNameHits]);
  const findTimelineHits = useMemo(() => {
    const startedNodes = new Set(
      nodes.filter((n) => hasTimestamp(n.started_at)).map((n) => n.id),
    );
    return findNameHits.filter((h) => startedNodes.has(h.nodeID));
  }, [findNameHits, nodes]);
  const findMatchedNodesByTimeline = useMemo(() => {
    const set = new Set<string>();
    for (const h of findTimelineHits) set.add(h.nodeID);
    return set;
  }, [findTimelineHits]);
  const findMatchedStepsByTimeline = useMemo(() => {
    const set = new Set<string>();
    for (const h of findTimelineHits) {
      if (h.kind === "step") set.add(`${h.nodeID}::${h.stepID}`);
    }
    return set;
  }, [findTimelineHits]);
  type ResourceHit = { nodeID: string };
  const findResourceHits = useMemo<ResourceHit[]>(() => {
    const q = findQuery.trim().toLowerCase();
    if (!q) return [];
    return nodes
      .filter((n) => n.id.toLowerCase().includes(q))
      .map((n) => ({ nodeID: n.id }));
  }, [findQuery, nodes]);
  const findMatchedResourceNodes = useMemo(
    () => new Set(findResourceHits.map((h) => h.nodeID)),
    [findResourceHits],
  );
  type SetupHit = { fieldKey: string };
  const findSetupHits = useMemo<SetupHit[]>(() => {
    const q = findQuery.trim().toLowerCase();
    if (!q) return [];
    const out: SetupHit[] = [];
    const has = (s: string | undefined | null) =>
      !!s && s.toLowerCase().includes(q);
    const push = (k: string) => out.push({ fieldKey: k });
    if (has(run.id)) push("run-id");
    if (has(run.pipeline)) push("pipeline");
    if (has(run.trigger_source)) push("trigger");
    if (has(run.git_sha)) push("commit");
    if (has(run.git_branch)) push("branch");
    const inv = run.invocation ?? {};
    if (has(inv.binary_source)) push("binary");
    if (has(inv.cwd)) push("cwd");
    if (has(inv.log_path)) push("log_path");
    if (has(inv.reproducer)) push("reproducer");
    if (has(inv.inputs_hash)) push("inputs-hash");
    if (has(inv.plan_hash)) push("plan-hash");
    const flags = inv.flags ?? {};
    for (const [k, v] of Object.entries(flags)) {
      if (has(k) || has(String(v))) push(`flag-${k}`);
    }
    const args = inv.args ?? run.args ?? {};
    for (const [k, v] of Object.entries(args)) {
      if (has(k) || has(String(v))) push(`arg-${k}`);
    }
    for (const k of inv.trigger_env_keys ?? []) {
      if (has(k)) push(`env-${k}`);
    }
    return out;
  }, [findQuery, run]);
  const findMatchedSetupFields = useMemo(
    () => new Set(findSetupHits.map((h) => h.fieldKey)),
    [findSetupHits],
  );
  const findMatchedNodeAnnos = useMemo(() => {
    const map = new Map<string, Set<number>>();
    for (const h of findStructuredHits) {
      if (h.kind !== "node-anno") continue;
      let set = map.get(h.nodeID);
      if (!set) {
        set = new Set();
        map.set(h.nodeID, set);
      }
      set.add(h.annoIdx);
    }
    return map;
  }, [findStructuredHits]);
  const findMatchedStepAnnos = useMemo(() => {
    const map = new Map<string, Set<number>>();
    for (const h of findStructuredHits) {
      if (h.kind !== "step-anno") continue;
      const k = `${h.nodeID}::${h.stepID}`;
      let set = map.get(k);
      if (!set) {
        set = new Set();
        map.set(k, set);
      }
      set.add(h.annoIdx);
    }
    return map;
  }, [findStructuredHits]);
  const findMatchedLogsByNode = useMemo(() => {
    const out = new Map<string, Set<number>>();
    for (const m of findLogResults) {
      let set = out.get(m.node_id);
      if (!set) {
        set = new Set();
        out.set(m.node_id, set);
      }
      set.add(m.line);
    }
    return out;
  }, [findLogResults]);
  const findCounts: Partial<Record<TabKey, number>> = {
    summary: findStructuredHits.length,
    dag: findNameHits.length,
    timeline: findTimelineHits.length,
    setup: findSetupHits.length,
    resources: findResourceHits.length,
    logs: findLogTotal,
  };
  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) setFindCursor(0);
    });
    return () => {
      cancelled = true;
    };
  }, [findQuery, tab]);
  const [findActiveKey, setFindActiveKey] = useState<string | null>(null);
  const scrollToFindKey = (key: string, fallback?: string) => {
    requestAnimationFrame(() => {
      const el =
        (tabContentRef.current?.querySelector(
          `[data-find-key="${key}"]`,
        ) as HTMLElement | null) ??
        (fallback
          ? (tabContentRef.current?.querySelector(
              `[data-find-key="${fallback}"]`,
            ) as HTMLElement | null)
          : null);
      el?.scrollIntoView({ block: "center", behavior: "smooth" });
    });
  };
  const jumpFind = (idx: number) => {
    if (effectiveTab === "logs") {
      const len = findLogResults.length;
      if (len === 0) return;
      const wrapped = ((idx % len) + len) % len;
      setFindCursor(wrapped);
      const m = findLogResults[wrapped];
      setFindLogFocus({ nodeID: m.node_id, line: m.line });
      return;
    }
    if (effectiveTab === "resources") {
      const len = findResourceHits.length;
      if (len === 0) return;
      const wrapped = ((idx % len) + len) % len;
      setFindCursor(wrapped);
      const h = findResourceHits[wrapped];
      const key = `resource-node::${h.nodeID}`;
      setFindActiveKey(key);
      scrollToFindKey(key);
      return;
    }
    if (effectiveTab === "setup") {
      const len = findSetupHits.length;
      if (len === 0) return;
      const wrapped = ((idx % len) + len) % len;
      setFindCursor(wrapped);
      const h = findSetupHits[wrapped];
      const key = `setup::${h.fieldKey}`;
      setFindActiveKey(key);
      scrollToFindKey(key);
      return;
    }
    const activeHits =
      effectiveTab === "timeline"
        ? findTimelineHits
        : effectiveTab === "dag"
          ? findNameHits
          : findStructuredHits;
    const len = activeHits.length;
    if (len === 0) return;
    const wrapped = ((idx % len) + len) % len;
    setFindCursor(wrapped);
    const hit = activeHits[wrapped];
    const key = findHitDomKey(hit);
    setFindActiveKey(key);
    if (effectiveTab === "summary") {
      if (selectedStep && selected) {
        onSelectStep(selected.id, null);
      }
      const fallback = hit.kind === "step" ? `node::${hit.nodeID}` : undefined;
      scrollToFindKey(key, fallback);
      return;
    }
    if (hit.kind === "step" || hit.kind === "step-anno") {
      onSelectStep(hit.nodeID, hit.stepID);
    } else {
      onSelectNode(hit.nodeID);
    }
  };
  const nextFind = () => jumpFind(findCursor + 1);
  const prevFind = () => jumpFind(findCursor - 1);
  const [findLogFocus, setFindLogFocus] = useState<{
    nodeID: string;
    line: number;
  } | null>(null);
  useEffect(() => {
    if (!pendingLogFocus) return;
    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      setTab("logs");
      setFindLogFocus(pendingLogFocus);
      onAdoptPendingLogFocus?.(pendingLogFocus);
      onConsumePendingLogFocus?.();
    });
    return () => {
      cancelled = true;
    };
  }, [
    pendingLogFocus,
    setTab,
    onAdoptPendingLogFocus,
    onConsumePendingLogFocus,
  ]);
  const hadFindQueryRef = useRef(false);
  useEffect(() => {
    if (findQuery.trim() !== "") {
      hadFindQueryRef.current = true;
      return;
    }
    if (!hadFindQueryRef.current) return;
    hadFindQueryRef.current = false;
    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      setFindLogFocus(null);
      setFindActiveKey(null);
    });
    return () => {
      cancelled = true;
    };
  }, [findQuery]);
  const visibleTabs = buildVisibleTabs(
    nodes,
    findQuery.trim() ? findCounts : null,
  );

  const waiting = waitingNode(run, nodes);
  const selectedId = selected?.id ?? null;
  const tabContentRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    tabContentRef.current?.scrollTo({ top: 0 });
  }, [tab]);
  const prevSelectedRef = useRef<string | null>(selectedId);

  useEffect(() => {
    prevSelectedRef.current = selectedId;
  }, [selectedId]);

  const effectiveTab: TabKey =
    visibleTabs.find((t) => t.key === tab)?.key ??
    visibleTabs[0]?.key ??
    "logs";

  return (
    <>
      <div className="border-b border-[var(--border)] shrink-0">
        <div data-testid="run-header" className="flex flex-wrap items-center gap-2 px-4 py-2 text-xs min-w-0">
          <div className="flex flex-wrap items-center gap-2 min-w-0 max-w-full break-words [overflow-wrap:anywhere]">
            <StatusLabel status={waiting ? "waiting" : run.status} />
            {waiting && (
              <span className="text-yellow-400">
                No job executing: {waiting.id} {jobWaitText(waiting)}
              </span>
            )}
            <span className="text-cyan-400">{repoLabel(run)}</span>
            <span className="text-[var(--muted)]">/</span>
            <span className="font-bold text-sm text-violet-300">
              {run.pipeline}
            </span>
          </div>
          <span
            className="font-mono text-[var(--muted)] cursor-pointer hover:text-[var(--foreground)] min-w-0 max-w-full break-all"
            onClick={() => navigator.clipboard.writeText(run.id)}
            title="copy run id"
          >
            #{run.id}
          </span>
          <RunRequester requester={run.trigger_user} agent={run.agent} className="text-xs" />
          {


                                                      }
          <span
            className="font-mono text-[var(--muted)] min-w-0 max-w-full break-words"
            title={`${runStartedAt(run) ? `Started ${fmtFullDate(run.started_at)}` : `Not started · Queued ${fmtFullDate(runTimestamp(run) ?? "")}`}${
              run.finished_at
                ? `\nFinished ${fmtFullDate(run.finished_at)}`
                : ""
            }`}
          >
            {runStartedAt(run) ? fmtDateTime(run.started_at) : `Not started · Queued ${fmtDateTime(runTimestamp(run) ?? "")}`}
          </span>
          <RerunModeChip run={run} />
          <span className="ml-auto flex flex-wrap justify-end items-center gap-2 max-w-full">
            <AttemptsDropdown currentRunID={run.id} />
            {runIsActive && <CancelButton runId={run.id} onDone={onRefresh} />}
            {!run.uncommitted_changes && <RetryButton runId={run.id} onDone={onRefresh} runNow={run.error?.startsWith("run did not start: out of credits:")} />}
            <button
              onClick={() => setShowTrigger(!showTrigger)}
              className="bg-green-500/20 text-green-400 border border-green-500/30 px-2 py-1 rounded text-xs font-medium hover:bg-green-500/30 transition-colors"
            >
              Run
            </button>
          </span>
        </div>

        <RunNotices notices={notices} stepsUnavailable={stepsUnavailable} />
        <div className="px-4 pb-2">
          <ReuseSummary
            run={run}
            nodes={nodes}
            reusedIDs={reusedNodeIDs ?? null}
            priorRunID={reusedPriorRunID ?? null}
          />
          {run.retry_of && run.retry_reason && (
            <div className="text-[10px] text-[var(--muted)] py-1" data-testid="retry-reason">
              Retry reason: <span className="text-[var(--fg)]">{run.retry_reason}</span>
            </div>
          )}
          <DebugPausePanel runID={run.id} runStatus={run.status} />
        </div>

        <PendingApprovalsBanner
          runID={run.id}
          nodes={nodes}
          onSelectNode={onSelectNode}
        />
      </div>

      {showTrigger && (
        <div className="border-b border-[var(--border)] shrink-0 p-4">
          <TriggerForm
            pipeline={run.pipeline}
            onTriggered={() => {
              setShowTrigger(false);
              onRefresh();
            }}
            onClose={() => setShowTrigger(false)}
          />
        </div>
      )}

      <div className="border-b border-[var(--border)] shrink-0 flex items-center gap-1 px-2 bg-[var(--surface)] overflow-x-auto">
        {visibleTabs.map((t) => {
          const isFindActive = findQuery.trim() !== "";
          const isFindBadge = isFindActive && findCounts[t.key] != null;
          return (
            <button
              key={t.key}
              data-tab-key={t.key}
              onClick={() => {
                if (effectiveTab === t.key) {
                  tabContentRef.current?.scrollTo({
                    top: 0,
                    behavior: "smooth",
                  });
                } else {
                  setTab(t.key);
                }
              }}
              className={`text-xs px-3 py-2 border-b-2 transition-colors -mb-px whitespace-nowrap rounded-t ${
                effectiveTab === t.key
                  ? "border-cyan-400 text-[var(--foreground)]"
                  : "border-transparent text-[var(--muted)] hover:text-[var(--foreground)]"
              }`}
            >
              <span className="font-semibold">{t.label}</span>
              {t.count && (
                <span
                  className={`ml-1.5 font-mono ${
                    isFindBadge && (findCounts[t.key] ?? 0) > 0
                      ? "text-fuchsia-300"
                      : "text-[var(--muted)]"
                  }`}
                >
                  {t.count}
                </span>
              )}
            </button>
          );
        })}
        <span className="flex-1" />
        <input
          type="text"
          value={findQuery}
          onChange={(e) => setFindQuery(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              if (e.shiftKey) prevFind();
              else nextFind();
            } else if (e.key === "Escape") {
              setFindQuery("");
            }
          }}
          placeholder="find in run"
          className="text-[11px] font-mono px-2 py-1 my-1 rounded bg-[#0d1117] border border-[var(--border)] focus:border-[var(--accent)] outline-none text-[#c9d1d9] placeholder:text-[var(--muted)] w-44"
        />
        {findQuery.trim() !== "" && (
          <div className="flex items-center gap-1 text-[10px] text-[var(--muted)]">
            <span className="font-mono tabular-nums">
              {(() => {
                const isLogs = effectiveTab === "logs";
                const total =
                  effectiveTab === "timeline"
                    ? findTimelineHits.length
                    : effectiveTab === "dag"
                      ? findNameHits.length
                      : effectiveTab === "resources"
                        ? findResourceHits.length
                        : effectiveTab === "setup"
                          ? findSetupHits.length
                          : isLogs
                            ? findLogTotal
                            : findStructuredHits.length;
                const len = isLogs ? findLogResults.length : total;
                if (isLogs && findLogSearching) return "searching…";
                if (isLogs && findLogError) {
                  return (
                    <span role="alert" title={findLogError} className="text-[var(--warning)]">
                      search failed
                    </span>
                  );
                }
                if (len === 0) return "0/0";
                return `${findCursor + 1}/${total}`;
              })()}
            </span>
            {effectiveTab === "logs" && !findLogSearching && findLogSkipped > 0 && (
              <span role="status" title={`${skippedLogsNote(findLogSkipped)}, so matches may be missing.`} className="text-[var(--warning)]">
                partial
              </span>
            )}
            <button
              onClick={prevFind}
              title="previous match (Shift+Enter)"
              className="px-1 py-0.5 rounded hover:text-[var(--foreground)] hover:bg-[#30363d] transition-colors"
            >
              ↑
            </button>
            <button
              onClick={nextFind}
              title="next match (Enter)"
              className="px-1 py-0.5 rounded hover:text-[var(--foreground)] hover:bg-[#30363d] transition-colors mr-2"
            >
              ↓
            </button>
          </div>
        )}
      </div>

      <div
        ref={tabContentRef}
        className="flex-1 overflow-y-auto bg-[#0d1117] relative"
      >
        {effectiveTab === "logs" && (
          <div className="p-4">
            <LogsPane
              run={run}
              node={selected}
              nodes={nodes}
              focusStep={selectedStep}
              onSelectNode={onSelectNode}
              externalFindFocus={findLogFocus}
              findMatchedLogsByNode={findMatchedLogsByNode}
            />
          </div>
        )}
        {effectiveTab === "resources" && (
          <div className="p-4">
            <AllNodesResources
              run={run}
              nodes={nodes}
              focusNode={selected?.id || null}
              onSelectNode={onSelectNode}
              findMatched={findMatchedResourceNodes}
              findActiveKey={findActiveKey}
            />
          </div>
        )}
        {effectiveTab === "dag" && nodes.length === 0 && (
          <div className="p-4">
            <div
              className="rounded-lg border border-dashed border-[var(--border)] p-6 text-sm"
              data-testid="dag-empty"
            >
              <div className="font-medium">No DAG for this run</div>
              <div className="mt-1 text-[var(--muted)]">
                {run.finished_at
                  ? "The run ended before its pipeline planned any nodes."
                  : "The pipeline has not planned any nodes yet."}
              </div>
              {run.error ? (
                <pre className="mt-3 whitespace-pre-wrap break-words font-mono text-xs text-red-300">
                  {run.error}
                </pre>
              ) : null}
              {planFailureHint(run, nodes) ? (
                <div className="mt-2 text-[var(--muted)]" data-testid="plan-failure-hint">
                  {planFailureHint(run, nodes)}
                </div>
              ) : null}
            </div>
          </div>
        )}
        {effectiveTab === "dag" && nodes.length > 0 && (
          <div className="p-4">
            <DAG
              nodes={nodes}
              selected={selected?.id || null}
              selectedStep={selectedStep}
              onSelect={onSelectNode}
              onSelectStep={onSelectStep}
              findMatched={findMatchedNodesByName}
              findMatchedSteps={findMatchedStepsByName}
              reusedNodeIDs={reusedNodeIDs ?? undefined}
            />
          </div>
        )}
        {effectiveTab === "timeline" && (
          <div className="p-4">
            <ExecutionWaterfall
              run={run}
              nodes={nodes}
              focusNode={selected?.id || null}
              focusStep={selectedStep}
              onSelectNode={onSelectNode}
              onSelectStep={onSelectStep}
              findMatched={findMatchedNodesByTimeline}
              findMatchedSteps={findMatchedStepsByTimeline}
            />
          </div>
        )}
        {effectiveTab === "summary" && (
          <div className="flex flex-col gap-3 p-4">
            <RunSummariesList
              nodes={nodes}
              onSelectNode={onSelectNode}
              onSelectStep={onSelectStep}
            />
            <SummaryPanel
              run={run}
              nodes={nodes}
              collapsed={false}
              onToggle={() => {}}
              inline
              findMatched={findMatchedNodes}
              findMatchedErrors={findMatchedErrorNodes}
              findActiveKey={findActiveKey}
            />
            {selected && <ExecutionAttributionPanel node={selected} />}
            <RunAnnotationsList
              nodes={nodes}
              onSelectNode={onSelectNode}
              onSelectStep={onSelectStep}
              findActiveKey={findActiveKey}
              findMatchedNodeAnnos={findMatchedNodeAnnos}
              findMatchedStepAnnos={findMatchedStepAnnos}
            />
          </div>
        )}
        {effectiveTab === "setup" && (
          <div className="p-4">
            <SetupPanel
              run={run}
              collapsed={false}
              onToggle={() => {}}
              inline
              onOpenRun={(id) => {
                const el = document.querySelector(`[data-run-id="${id}"]`);
                if (el) (el as HTMLElement).click();
                else window.location.assign(new URL(`?run=${id}`, window.location.href));
              }}
              findMatchedFields={findMatchedSetupFields}
              findActiveKey={findActiveKey}
            />
          </div>
        )}
      </div>
    </>
  );
}

function PendingApprovalsBanner({
  runID,
  nodes,
  onSelectNode,
}: {
  runID: string;
  nodes: RunNode[];
  onSelectNode: (id: string | null) => void;
}) {
  const pending = nodes.filter((n) => n.status === "approval_pending");
  if (pending.length === 0) return null;
  return (
    <div className="px-4 pb-3 space-y-2">
      {pending.map((n) => (
        <div key={n.id}>
          <button
            onClick={() => onSelectNode(n.id)}
            className="w-full text-left text-[10px] font-bold uppercase tracking-wider text-yellow-300 hover:text-yellow-200 transition-colors mb-1 flex items-center gap-2"
          >
            <span className="w-2 h-2 rounded-full bg-yellow-400 animate-pulse" />
            Awaiting approval · {n.id}
          </button>
          <ApprovalPane runID={runID} nodeID={n.id} />
        </div>
      ))}
    </div>
  );
}


function LogsPane({
  run,
  node,
  nodes,
  focusStep,
  onSelectNode,
  externalFindFocus,
  findMatchedLogsByNode,
}: {
  run: Run;
  node: RunNode | null;
  nodes?: RunNode[];
  focusStep?: string | null;
  onSelectNode?: (id: string) => void;
  externalFindFocus?: { nodeID: string; line: number } | null;
  findMatchedLogsByNode?: Map<string, Set<number>>;
}) {
  return (
    <AllNodesLogs
      run={run}
      nodes={nodes || []}
      focusNode={node?.id || null}
      focusStep={focusStep ?? null}
      onSelectNode={onSelectNode}
      externalFindFocus={externalFindFocus ?? null}
      findMatchedLogsByNode={findMatchedLogsByNode}
    />
  );
}

function SingleNodeLogs({
  run,
  node,
  focusStep,
  focusLine,
  findLineSet,
  findCurrentLine,
}: {
  run: Run;
  node: RunNode;
  focusStep?: string | null;
  focusLine?: number | null;
  findLineSet?: Set<number>;
  findCurrentLine?: number | null;
}) {
  if (node.status === "pending") {
    return (
      <div className="text-sm text-[var(--muted)]">
        {jobWaitText(node) || "This job has not started."}
      </div>
    );
  }
  const steps = node.work?.steps;
  const body =
    node.status === "approval_pending" || !node.finished_at ? (
      <StreamingLogs
        key={`stream:${run.id}:${node.id}`}
        runID={run.id}
        nodeID={node.id}
        focusStep={focusStep}
        focusLine={focusLine}
        steps={steps}
        findLineSet={findLineSet}
        findCurrentLine={findCurrentLine}
      />
    ) : (
      <StoredLogs
        key={`stored:${run.id}:${node.id}`}
        runID={run.id}
        nodeID={node.id}
        focusStep={focusStep}
        focusLine={focusLine}
        steps={steps}
        findLineSet={findLineSet}
        findCurrentLine={findCurrentLine}
        failedBeforeStart={!!node.error && !node.execution_attempts?.length}
      />
    );
  return (
    <div className="flex flex-col gap-2">
      <NodeLogSummary node={node} />
      {body}
    </div>
  );
}

function NodeLogSummary({ node }: { node: RunNode }) {
  const outcome = node.outcome || node.status;
  const isFailed =
    outcome === "failed" || node.status === "failed" || !!node.error;
  const isRunning = !node.finished_at && node.status !== "pending";
  const annotations = collectNodeAnnotations(node);
  const wait = jobWaitText(node);
  if (
    !isFailed &&
    !isRunning &&
    !node.failure_reason &&
    !node.error &&
    !wait &&
    annotations.length === 0
  ) {
    return null;
  }
  const tone = isFailed
    ? "border-red-500/40 bg-red-500/5"
    : isRunning
      ? "border-indigo-500/40 bg-indigo-500/5"
      : "border-[var(--border)] bg-[#161b22]";
  const labelTone = isFailed
    ? "text-red-300"
    : isRunning
      ? "text-indigo-300"
      : "text-[var(--muted)]";
  return (
    <div className={`border rounded-lg p-2 text-xs ${tone}`}>
      <div className="flex items-center gap-2 flex-wrap">
        <span
          className={`uppercase tracking-wider font-bold text-[10px] ${labelTone}`}
        >
          {outcome}
        </span>
        {node.failure_reason && (
          <span className="font-mono text-[10px] text-red-300/80">
            {node.failure_reason}
          </span>
        )}
        {node.duration_ms > 0 && (
          <span className="font-mono text-[10px] text-[var(--muted)] ml-auto">
            {fmtMs(node.duration_ms)}
          </span>
        )}
      </div>
      {node.error && (
        <div
          className="mt-1 font-mono text-[11px] text-red-300/90 whitespace-pre-wrap break-words"
          dangerouslySetInnerHTML={{ __html: ansiToHtml(node.error) }}
        />
      )}
      {!node.error && wait && (
        <div className="mt-1 font-mono text-[11px] text-[var(--muted)] whitespace-pre-wrap break-words">
          {wait}
        </div>
      )}
      {annotations.length > 0 && (
        <ul className="mt-2 flex flex-col gap-0.5">
          {annotations.map((a, i) => (
            <li
              key={i}
              className="font-mono text-[11px] text-[var(--foreground)] flex items-start gap-1.5"
            >
              {a.stepID ? (
                <>
                  <span
                    className="text-violet-300 shrink-0"
                    title={`step ${a.stepID}`}
                  >
                    {a.stepID}
                  </span>
                  <span className="text-[var(--muted)] shrink-0">›</span>
                </>
              ) : (
                <span className="text-[var(--muted)] shrink-0">›</span>
              )}
              <span className="whitespace-pre-wrap break-words">{a.text}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function RunSummariesList({
  nodes,
  onSelectNode,
  onSelectStep,
}: {
  nodes: RunNode[];
  onSelectNode: (id: string | null) => void;
  onSelectStep: (nodeId: string, stepId: string | null) => void;
}) {
  type Card =
    | { kind: "node"; node: RunNode; md: string; key: string }
    | {
        kind: "step";
        node: RunNode;
        stepID: string;
        md: string;
        key: string;
      };
  const cards: Card[] = [];
  for (const n of nodes) {
    if (n.summary && n.summary.trim() !== "") {
      cards.push({ kind: "node", node: n, md: n.summary, key: n.id });
    }
    for (const s of n.work?.steps ?? []) {
      if (s.summary && s.summary.trim() !== "") {
        cards.push({
          kind: "step",
          node: n,
          stepID: s.id,
          md: s.summary,
          key: `${n.id}::${s.id}`,
        });
      }
    }
  }
  const [rawKeys, setRawKeys] = useState<Set<string>>(new Set());
  const toggleRaw = (k: string) =>
    setRawKeys((prev) => {
      const next = new Set(prev);
      if (next.has(k)) next.delete(k);
      else next.add(k);
      return next;
    });
  if (cards.length === 0) return null;
  return (
    <div className="flex flex-col gap-2">
      <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)]">
        Summaries ({cards.length})
      </div>
      {cards.map((c) => (
        <div
          key={c.key}
          className="border border-[var(--border)] rounded bg-[#0d1117]"
        >
          <div className="flex items-center gap-1.5 px-3 py-1.5 border-b border-[var(--border)] text-xs font-mono">
            <span
              className={`w-2 h-2 rounded-full shrink-0 ${outcomeDot(c.node.outcome, c.node.status)}`}
            />
            <button
              onClick={() => onSelectNode(c.node.id)}
              className="text-[var(--accent)] hover:underline truncate"
              title={`select ${c.node.id}`}
            >
              {c.node.id}
            </button>
            {c.kind === "step" && (
              <>
                <span className="text-[var(--muted)] shrink-0">›</span>
                <button
                  onClick={() => onSelectStep(c.node.id, c.stepID)}
                  className="text-violet-300 hover:underline truncate"
                  title={`select step ${c.stepID}`}
                >
                  {c.stepID}
                </button>
              </>
            )}
          </div>
          <div className="p-3">
            <SummaryCard
              md={c.md}
              raw={rawKeys.has(c.key)}
              onToggle={() => toggleRaw(c.key)}
            />
          </div>
        </div>
      ))}
    </div>
  );
}

function SummaryCard({
  md,
  raw,
  onToggle,
}: {
  md: string;
  raw: boolean;
  onToggle: () => void;
}) {
  const [copied, setCopied] = useState(false);
  const copy = () => {
    if (typeof navigator === "undefined" || !navigator.clipboard) return;
    navigator.clipboard.writeText(md).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 1200);
    });
  };
  return (
    <div className="relative group">
      <div className="absolute top-0 right-0 flex items-center gap-1 opacity-60 hover:opacity-100 transition-opacity">
        <button
          onClick={onToggle}
          title={raw ? "show rendered markdown" : "show raw markdown source"}
          className="text-[10px] font-mono px-1.5 py-0.5 rounded border border-[var(--border)] text-[var(--muted)] hover:text-[var(--foreground)] hover:border-[var(--foreground)] bg-[#0d1117]"
        >
          {raw ? "pretty" : "raw"}
        </button>
        <button
          onClick={copy}
          title="copy markdown source"
          className="text-[10px] font-mono px-1.5 py-0.5 rounded border border-[var(--border)] text-[var(--muted)] hover:text-[var(--foreground)] hover:border-[var(--foreground)] bg-[#0d1117]"
        >
          {copied ? "copied" : "copy"}
        </button>
      </div>
      {raw ? (
        <pre className="text-[11px] font-mono whitespace-pre-wrap break-words text-[var(--foreground)] bg-[#161b22] border border-[var(--border)] rounded p-2 pr-20">
          {md}
        </pre>
      ) : (
        <div className="text-[12px] pr-20">
          <MarkdownBody md={md} />
        </div>
      )}
    </div>
  );
}

function RunAnnotationsList({
  nodes,
  onSelectNode,
  onSelectStep,
  findActiveKey,
  findMatchedNodeAnnos,
  findMatchedStepAnnos,
}: {
  nodes: RunNode[];
  onSelectNode: (id: string | null) => void;
  onSelectStep: (nodeId: string, stepId: string | null) => void;
  findActiveKey?: string | null;
  findMatchedNodeAnnos?: Map<string, Set<number>>;
  findMatchedStepAnnos?: Map<string, Set<number>>;
}) {
  const groups = nodes
    .map((n) => {
      const stepAnnos = (n.work?.steps ?? [])
        .map((s) => ({ stepID: s.id, annos: s.annotations ?? [] }))
        .filter((sg) => sg.annos.length > 0);
      const stepTexts = new Set<string>();
      for (const sg of stepAnnos) for (const a of sg.annos) stepTexts.add(a);
      const nodeAnnos = (n.annotations ?? [])
        .map((text, idx) => ({ idx, text }))
        .filter((a) => !stepTexts.has(a.text));
      const total =
        nodeAnnos.length +
        stepAnnos.reduce((acc, sg) => acc + sg.annos.length, 0);
      return { node: n, nodeAnnos, stepAnnos, total };
    })
    .filter((g) => g.total > 0);
  if (groups.length === 0) {
    return (
      <div className="text-xs text-[var(--muted)]">
        No annotations on this run. Steps can post one with{" "}
        <span className="font-mono">sparkwing.Annotate(ctx, msg)</span>.
      </div>
    );
  }
  const total = groups.reduce((acc, g) => acc + g.total, 0);
  const annoCls = (key: string, match: boolean): string => {
    if (findActiveKey === key) {
      return "bg-fuchsia-400/30 ring-1 ring-fuchsia-400";
    }
    if (match) return "bg-fuchsia-400/15 ring-1 ring-fuchsia-400/40";
    return "";
  };
  type Row =
    | { kind: "node"; nodeID: string; idx: number; text: string; key: string }
    | {
        kind: "step";
        nodeID: string;
        stepID: string;
        idx: number;
        text: string;
        key: string;
      };
  const rows: Row[] = [];
  for (const g of groups) {
    for (const a of g.nodeAnnos) {
      rows.push({
        kind: "node",
        nodeID: g.node.id,
        idx: a.idx,
        text: a.text,
        key: `node-anno::${g.node.id}::${a.idx}`,
      });
    }
    for (const sg of g.stepAnnos) {
      sg.annos.forEach((text, i) => {
        rows.push({
          kind: "step",
          nodeID: g.node.id,
          stepID: sg.stepID,
          idx: i,
          text,
          key: `step-anno::${g.node.id}::${sg.stepID}::${i}`,
        });
      });
    }
  }
  return (
    <div className="flex flex-col gap-1">
      <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)]">
        Annotations ({total})
      </div>
      <ul className="flex flex-col">
        {rows.map((r) => {
          const match =
            r.kind === "node"
              ? (findMatchedNodeAnnos?.get(r.nodeID)?.has(r.idx) ?? false)
              : (findMatchedStepAnnos
                  ?.get(`${r.nodeID}::${r.stepID}`)
                  ?.has(r.idx) ?? false);
          return (
            <li
              key={r.key}
              data-find-key={r.key}
              className={`font-mono text-[11px] flex items-center gap-1.5 px-1 py-0.5 rounded ${annoCls(r.key, match)}`}
            >
              <button
                onClick={() => onSelectNode(r.nodeID)}
                className="text-[var(--accent)] hover:underline shrink-0 truncate max-w-[10rem]"
                title={`select ${r.nodeID}`}
              >
                {r.nodeID}
              </button>
              <span className="text-[var(--muted)] shrink-0">›</span>
              {r.kind === "step" && (
                <>
                  <button
                    onClick={() => onSelectStep(r.nodeID, r.stepID)}
                    className="text-violet-300 shrink-0 truncate max-w-[10rem] hover:underline"
                    title={`select step ${r.stepID}`}
                  >
                    {r.stepID}
                  </button>
                  <span className="text-[var(--muted)] shrink-0">›</span>
                </>
              )}
              <span className="text-[var(--foreground)] truncate flex-1">
                {r.text}
              </span>
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function AllNodesLogs({
  run,
  nodes,
  focusNode,
  focusStep,
  onSelectNode,
  externalFindFocus,
  findMatchedLogsByNode,
}: {
  run: Run;
  nodes: RunNode[];
  focusNode?: string | null;
  focusStep?: string | null;
  onSelectNode?: (id: string) => void;
  externalFindFocus?: { nodeID: string; line: number } | null;
  findMatchedLogsByNode?: Map<string, Set<number>>;
}) {
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const [flashing, setFlashing] = useState<Set<string>>(new Set());
  const toggle = (id: string) => {
    const wasOpen = expanded.has(id);
    const wrapper = document.querySelector(
      `[data-log-node-id="${id}"]`,
    ) as HTMLElement | null;
    const header = wrapper?.firstElementChild as HTMLElement | null;
    let wasStuck = false;
    if (wasOpen && wrapper && header) {
      wasStuck =
        header.getBoundingClientRect().top >
        wrapper.getBoundingClientRect().top + 1;
    }
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
    if (wasOpen) {
      setFlashing((prev) => {
        const next = new Set(prev);
        next.add(id);
        return next;
      });
      setTimeout(() => {
        setFlashing((prev) => {
          const next = new Set(prev);
          next.delete(id);
          return next;
        });
      }, 700);
    }
    if (wasOpen && wasStuck) {
      requestAnimationFrame(() => {
        wrapper?.scrollIntoView({ block: "start", behavior: "auto" });
      });
    }
  };
  useEffect(() => {
    if (!focusNode) return;
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) setExpanded(new Set([focusNode]));
    });
    requestAnimationFrame(() => {
      if (cancelled) return;
      const el = document.querySelector(
        `[data-log-node-id="${focusNode}"]`,
      ) as HTMLElement | null;
      el?.scrollIntoView({ block: "start", behavior: "smooth" });
    });
    return () => {
      cancelled = true;
    };
  }, [focusNode]);
  useEffect(() => {
    if (!externalFindFocus) return;
    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      setExpanded((prev) => {
        if (prev.has(externalFindFocus.nodeID) && prev.size === 1) return prev;
        return new Set([externalFindFocus.nodeID]);
      });
    });
    return () => {
      cancelled = true;
    };
  }, [externalFindFocus]);
  useEffect(() => {
    if (!findMatchedLogsByNode || findMatchedLogsByNode.size === 0) return;
    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      setExpanded((prev) => {
        const next = new Set(prev);
        for (const id of findMatchedLogsByNode.keys()) next.add(id);
        return next;
      });
    });
    return () => {
      cancelled = true;
    };
  }, [findMatchedLogsByNode]);
  if (nodes.length === 0) {
    return (
      <div className="text-sm text-[var(--muted)]">
        No nodes for this run yet.
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-2 text-[10px] text-[var(--muted)] mb-1">
        <span className="shrink-0">
          All nodes -- expand a node to load its logs
        </span>
        <span className="flex-1" />
        <div className="flex items-center gap-2">
          <button
            onClick={() => setExpanded(new Set(nodes.map((n) => n.id)))}
            className="hover:text-[var(--foreground)] underline-offset-2 hover:underline"
          >
            expand all
          </button>
          <button
            onClick={() => setExpanded(new Set())}
            className="hover:text-[var(--foreground)] underline-offset-2 hover:underline"
          >
            collapse all
          </button>
        </div>
      </div>
      {nodes.map((n) => {
        const open = expanded.has(n.id);
        const dur = nodeDuration(n);
        const isFocus = focusNode === n.id;
        return (
          <div
            key={n.id}
            data-log-node-id={n.id}
            className={`border rounded bg-[#0d1117] ${
              isFocus ? "border-violet-400" : "border-[var(--border)]"
            }`}
          >
            <div
              onClick={() => toggle(n.id)}
              className={`sticky top-0 z-30 flex items-center gap-2 px-2 py-1.5 cursor-pointer transition-colors rounded-t ${
                flashing.has(n.id)
                  ? "bg-purple-500/40"
                  : "bg-[#0d1117] hover:bg-[#1e293b]"
              }`}
            >
              <span className="text-[var(--muted)] w-3 text-center text-xs">
                {open ? "▾" : "▸"}
              </span>
              <span
                className={`w-2 h-2 rounded-full shrink-0 ${outcomeDot(n.outcome, n.status)}`}
              />
              {onSelectNode ? (
                <button
                  onClick={(e) => {
                    e.stopPropagation();
                    onSelectNode(n.id);
                  }}
                  className="font-mono text-xs text-left truncate max-w-[24rem] text-[var(--accent)] hover:underline"
                  title={`select ${n.id}`}
                >
                  {n.id}
                </button>
              ) : (
                <span
                  className="font-mono text-xs truncate max-w-[24rem]"
                  title={n.id}
                >
                  {n.id}
                </span>
              )}
              <NodeAttrChips n={n} />
              <span className="flex-1" />
              {(() => {
                const annos = collectNodeAnnotations(n);
                if (annos.length === 0) return null;
                return (
                  <span
                    className="text-[10px] font-mono text-cyan-300 shrink-0"
                    title={`${annos.length} annotation${annos.length === 1 ? "" : "s"}:\n${annos.map((a) => (a.stepID ? `${a.stepID} › ${a.text}` : a.text)).join("\n")}`}
                  >
                    › {annos.length}
                  </span>
                );
              })()}
              <span className="text-[10px] font-mono text-[var(--muted)] shrink-0">
                {n.outcome || n.status}
              </span>
              {dur > 0 && (
                <span className="text-[10px] font-mono text-[var(--muted)] shrink-0">
                  {fmtMs(dur)}
                </span>
              )}
            </div>
            {open && (
              <div className="border-t border-[var(--border)] p-2">
                <SingleNodeLogs
                  run={run}
                  node={n}
                  focusStep={isFocus ? (focusStep ?? null) : null}
                  focusLine={
                    externalFindFocus?.nodeID === n.id
                      ? externalFindFocus.line
                      : null
                  }
                  findLineSet={findMatchedLogsByNode?.get(n.id)}
                  findCurrentLine={
                    externalFindFocus?.nodeID === n.id
                      ? externalFindFocus.line
                      : null
                  }
                />
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}

function AllNodesResources({
  run,
  nodes,
  focusNode,
  onSelectNode,
  findMatched,
  findActiveKey,
}: {
  run: Run;
  nodes: RunNode[];
  focusNode?: string | null;
  onSelectNode?: (id: string) => void;
  findMatched?: Set<string>;
  findActiveKey?: string | null;
}) {
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const toggle = (id: string) =>
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  useEffect(() => {
    if (!focusNode) return;
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) setExpanded(new Set([focusNode]));
    });
    requestAnimationFrame(() => {
      if (cancelled) return;
      const el = document.querySelector(
        `[data-resource-node-id="${focusNode}"]`,
      ) as HTMLElement | null;
      el?.scrollIntoView({ block: "start", behavior: "smooth" });
    });
    return () => {
      cancelled = true;
    };
  }, [focusNode]);
  useEffect(() => {
    if (!findActiveKey?.startsWith("resource-node::")) return;
    const id = findActiveKey.slice("resource-node::".length);
    let cancelled = false;
    queueMicrotask(() => {
      if (cancelled) return;
      setExpanded((prev) => {
        if (prev.has(id)) return prev;
        const next = new Set(prev);
        next.add(id);
        return next;
      });
    });
    return () => {
      cancelled = true;
    };
  }, [findActiveKey]);
  if (nodes.length === 0) {
    return (
      <div className="text-sm text-[var(--muted)]">
        No nodes for this run yet.
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center justify-between text-[10px] text-[var(--muted)] mb-1">
        <span>All nodes -- expand to load CPU / memory over time</span>
        <div className="flex items-center gap-2">
          <button
            onClick={() => setExpanded(new Set(nodes.map((n) => n.id)))}
            className="hover:text-[var(--foreground)] underline-offset-2 hover:underline"
          >
            expand all
          </button>
          <button
            onClick={() => setExpanded(new Set())}
            className="hover:text-[var(--foreground)] underline-offset-2 hover:underline"
          >
            collapse all
          </button>
        </div>
      </div>
      {nodes.map((n) => {
        const open = expanded.has(n.id);
        const dur = nodeDuration(n);
        const isFocus = focusNode === n.id;
        const isRunning = !n.finished_at && n.status !== "pending";
        const findKey = `resource-node::${n.id}`;
        const isFindHit = findMatched?.has(n.id) ?? false;
        const isFindCurrent = findActiveKey === findKey;
        const findCls = isFindCurrent
          ? "ring-2 ring-fuchsia-400 bg-fuchsia-400/10"
          : isFindHit
            ? "ring-1 ring-fuchsia-400/60"
            : "";
        return (
          <div
            key={n.id}
            data-resource-node-id={n.id}
            data-find-key={findKey}
            className={`border rounded bg-[#0d1117] ${isFocus ? "border-violet-400" : "border-[var(--border)]"} ${findCls}`}
          >
            <div
              onClick={() => toggle(n.id)}
              className="flex items-center gap-2 px-2 py-1.5 cursor-pointer hover:bg-[var(--surface-raised)] transition-colors"
            >
              <span className="text-[var(--muted)] w-3 text-center text-xs">
                {open ? "▾" : "▸"}
              </span>
              <span
                className={`w-2 h-2 rounded-full shrink-0 ${outcomeDot(n.outcome, n.status)}`}
              />
              {onSelectNode ? (
                <button
                  onClick={(e) => {
                    e.stopPropagation();
                    onSelectNode(n.id);
                  }}
                  className="font-mono text-xs text-left truncate max-w-[24rem] text-[var(--accent)] hover:underline"
                  title={`select ${n.id}`}
                >
                  {n.id}
                </button>
              ) : (
                <span
                  className="font-mono text-xs truncate max-w-[24rem]"
                  title={n.id}
                >
                  {n.id}
                </span>
              )}
              <span className="flex-1" />
              {(() => {
                const annos = collectNodeAnnotations(n);
                if (annos.length === 0) return null;
                return (
                  <span
                    className="text-[10px] font-mono text-cyan-300 shrink-0"
                    title={`${annos.length} annotation${annos.length === 1 ? "" : "s"}:\n${annos.map((a) => (a.stepID ? `${a.stepID} › ${a.text}` : a.text)).join("\n")}`}
                  >
                    › {annos.length}
                  </span>
                );
              })()}
              <span className="text-[10px] font-mono text-[var(--muted)] shrink-0">
                {n.outcome || n.status}
              </span>
              {dur > 0 && (
                <span className="text-[10px] font-mono text-[var(--muted)] shrink-0">
                  {fmtMs(dur)}
                </span>
              )}
            </div>
            {open && (
              <div className="border-t border-[var(--border)] p-2">
                <ResourceChart
                  runID={run.id}
                  node={n}
                  isRunning={isRunning}
                />
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}

function StreamingLogs({
  runID,
  nodeID,
  focusStep,
  focusLine,
  steps,
  findLineSet,
  findCurrentLine,
}: {
  runID: string;
  nodeID: string;
  focusStep?: string | null;
  focusLine?: number | null;
  steps?: NodeWorkStep[];
  findLineSet?: Set<number>;
  findCurrentLine?: number | null;
}) {
  const [lines, setLines] = useState<string[]>([]);
  const [interrupted, setInterrupted] = useState(false);
  const endRef = useRef<HTMLDivElement>(null);
  const parsed = useMemo(() => parseLogLines(lines), [lines]);

  useEffect(() => {
    const url = getNodeStreamUrl(runID, nodeID);
    const es = openEventStream(url);
    es.onmessage = (e) => {
      const incoming = (e.data as string).split("\n").filter((s) => s !== "");
      setLines((prev) => [...prev, ...incoming]);
    };
    es.addEventListener("stream_end", () => es.close());
    // The stream reconnects by itself unless the controller refuses it.
    es.onopen = () => setInterrupted(false);
    es.onerror = () => setInterrupted(true);
    return () => es.close();
  }, [runID, nodeID]);

  useEffect(() => {
    endRef.current?.scrollIntoView({ behavior: "smooth" });
  }, [lines.length]);

  const notice = interrupted && (
    <div role="status" className="text-sm text-[var(--warning)] p-4">
      Live log interrupted. Newer lines may be missing. Reload the page if it does not resume.
    </div>
  );
  if (lines.length === 0) {
    return notice || <div className="text-sm text-[var(--muted)] p-4">streaming...</div>;
  }
  return (
    <>
      {notice}
      <LogBucketView
        parsed={parsed}
        jobId={`${runID}-${nodeID}`}
        focusStep={focusStep}
        focusLine={focusLine}
        nodeSteps={steps}
        findLineSet={findLineSet}
        findCurrentLine={findCurrentLine}
      />
      <div ref={endRef} />
    </>
  );
}

function StoredLogs({
  runID,
  nodeID,
  focusStep,
  focusLine,
  steps,
  findLineSet,
  findCurrentLine,
  failedBeforeStart,
}: {
  runID: string;
  nodeID: string;
  focusStep?: string | null;
  focusLine?: number | null;
  steps?: NodeWorkStep[];
  findLineSet?: Set<number>;
  findCurrentLine?: number | null;
  failedBeforeStart?: boolean;
}) {
  const [text, setText] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [completeness, setCompleteness] = useState<LogCompleteness | null>(
    null,
  );
  const [completenessError, setCompletenessError] = useState<string | null>(null);
  const parsed = useMemo(
    () => (text === null ? null : parseLogLines(text.split("\n"))),
    [text],
  );

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const t = await getNodeLogs(runID, nodeID);
        if (!cancelled) setText(t);
      } catch (e) {
        if (!cancelled) setLoadError(e instanceof Error ? e.message : String(e));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [runID, nodeID]);

  // A node that just finished reads "streaming" until the runner's seal
  // lands or its grace runs out, so the verdict is asked for again until
  // it settles. A failed read is no verdict, so it is asked for again too.
  useEffect(() => {
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    const poll = async (attempt: number) => {
      let settled = false;
      let failure: string | null = null;
      try {
        const c = await getNodeLogCompleteness(runID, nodeID);
        if (cancelled) return;
        setCompleteness(c);
        settled = c === null || completenessSettled(c);
      } catch (e) {
        if (cancelled) return;
        failure = e instanceof Error ? e.message : String(e);
      }
      setCompletenessError(failure);
      if (!settled && attempt < 12) {
        timer = setTimeout(() => void poll(attempt + 1), 10_000);
      }
    };
    void poll(0);
    return () => {
      cancelled = true;
      if (timer !== null) clearTimeout(timer);
    };
  }, [runID, nodeID]);

  if (loadError) {
    return <div role="alert" className="text-sm text-[var(--warning)]">{loadError}</div>;
  }
  if (text === null || parsed === null) {
    return <div className="text-sm text-[var(--muted)]">loading...</div>;
  }
  const completenessNote = completenessError ? (
    <div role="alert" className="mt-2 text-xs text-[var(--warning)]">
      Whether this log is complete could not be checked. {completenessError}
    </div>
  ) : (
    <LogCompletenessLine completeness={completeness} />
  );
  if (text.trim() === "") {
    return (
      <>
        <div className="text-sm text-[var(--muted)]">
          {failedBeforeStart
            ? "This job failed before it started, so it has no logs; its error is shown above."
            : "No logs captured for this node."}
        </div>
        {completenessNote}
      </>
    );
  }
  return (
    <>
      <LogBucketView
        parsed={parsed}
        jobId={`${runID}-${nodeID}`}
        focusStep={focusStep}
        focusLine={focusLine}
        nodeSteps={steps}
        findLineSet={findLineSet}
        findCurrentLine={findCurrentLine}
      />
      {completenessNote}
    </>
  );
}


function DAG({
  nodes,
  selected,
  selectedStep,
  onSelect,
  onSelectStep,
  findMatched,
  findMatchedSteps,
  reusedNodeIDs,
}: {
  nodes: RunNode[];
  selected: string | null;
  selectedStep: string | null;
  onSelect: (id: string | null) => void;
  onSelectStep: (nodeId: string, stepId: string | null) => void;
  findMatched?: Set<string>;
  findMatchedSteps?: Set<string>;
  reusedNodeIDs?: Set<string>;
}) {
  const dagRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!selected) return;
    requestAnimationFrame(() => {
      const el = dagRef.current?.querySelector(
        `[data-node-id="${selected}"]`,
      ) as SVGGElement | null;
      el?.scrollIntoView({
        behavior: "smooth",
        block: "nearest",
        inline: "nearest",
      });
    });
  }, [selected]);
  const [hover, setHover] = useState<{
    node: RunNode;
    x: number;
    y: number;
  } | null>(null);
  const hoverTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const cancelHover = () => {
    if (hoverTimer.current !== null) {
      clearTimeout(hoverTimer.current);
      hoverTimer.current = null;
    }
  };
  const scheduleHover = (n: RunNode, x: number, y: number) => {
    cancelHover();
    hoverTimer.current = setTimeout(() => {
      setHover({ node: n, x, y });
      hoverTimer.current = null;
    }, 500);
  };
  useEffect(() => () => cancelHover(), []);
  const [chipHover, setChipHover] = useState<{
    text: string;
    x: number;
    y: number;
  } | null>(null);
  const [collapsedGroups, setCollapsedGroups] = useState<Set<string>>(
    new Set(),
  );
  const toggleCollapsedGroup = (name: string) =>
    setCollapsedGroups((prev) => {
      const next = new Set(prev);
      if (next.has(name)) next.delete(name);
      else next.add(name);
      return next;
    });
  const selectedNode = selected
    ? (nodes.find((n) => n.id === selected) ?? null)
    : null;
  const nodeW = 168;
  const nodeH = 38;
  const colGap = 64;
  const rowGap = 26;
  const padX = 12;
  const padY = 32;

  const byID = new Map(nodes.map((n) => [n.id, n]));
  const effectiveDeps = (n: RunNode): string[] => {
    const base = n.deps || [];
    if (n.on_failure_of) return [...base, n.on_failure_of];
    return base;
  };
  const level = new Map<string, number>();
  const resolve = (id: string): number => {
    const cached = level.get(id);
    if (cached !== undefined) return cached;
    const n = byID.get(id);
    if (!n) {
      level.set(id, 0);
      return 0;
    }
    const deps = effectiveDeps(n);
    if (deps.length === 0) {
      level.set(id, 0);
      return 0;
    }
    level.set(id, 0);
    let l = 0;
    for (const d of deps) {
      if (byID.has(d)) l = Math.max(l, resolve(d) + 1);
    }
    level.set(id, l);
    return l;
  };
  for (const n of nodes) resolve(n.id);

  const columns: RunNode[][] = [];
  for (const n of nodes) {
    const l = level.get(n.id) ?? 0;
    if (!columns[l]) columns[l] = [];
    columns[l].push(n);
  }
  const nodeOrder = new Map(nodes.map((n, i) => [n.id, i]));
  const nodeClusterKey = (n: RunNode): string => n.groups?.[0] || `:${n.id}`;
  for (const col of columns) {
    if (!col) continue;
    const anchor = new Map<string, number>();
    for (const n of col) {
      const k = nodeClusterKey(n);
      const idx = nodeOrder.get(n.id) ?? 0;
      const cur = anchor.get(k);
      if (cur === undefined || idx < cur) anchor.set(k, idx);
    }
    col.sort((a, b) => {
      const ka = nodeClusterKey(a);
      const kb = nodeClusterKey(b);
      if (ka !== kb) {
        return (anchor.get(ka) ?? 0) - (anchor.get(kb) ?? 0);
      }
      return (nodeOrder.get(a.id) ?? 0) - (nodeOrder.get(b.id) ?? 0);
    });
  }

  const charPxApprox = 7;
  const baseChrome = 24 + 46 + 16;
  const measureNodeW = (n: RunNode): number => {
    const w = Math.ceil(n.id.length * charPxApprox + baseChrome);
    return Math.max(140, Math.min(360, w));
  };
  const columnWidths: number[] = columns.map((col) =>
    col ? Math.max(...col.map(measureNodeW)) : 0,
  );
  const columnStartX: number[] = [];
  {
    let x = padX;
    columnWidths.forEach((w, i) => {
      columnStartX[i] = x;
      x += w + colGap;
    });
  }

  const groupFramePad = 8;
  const groupLabelOffset = 14;
  const primaryGroupOf = (n: RunNode): string => n.groups?.[0] || "";
  const pos = new Map<string, { x: number; y: number; w: number }>();
  const columnHeights: number[] = [];
  columns.forEach((col, ci) => {
    if (!col) return;
    let y = padY;
    const w = columnWidths[ci];
    let prevGroup: string | null = null;
    const collapsedSlot = new Map<string, number>();
    col.forEach((n, idx) => {
      const g = primaryGroupOf(n);
      const isCollapsed = g && collapsedGroups.has(g);
      if (isCollapsed) {
        const existingY = collapsedSlot.get(g);
        if (existingY !== undefined) {
          pos.set(n.id, { x: columnStartX[ci], y: existingY, w });
          return;
        }
      }
      if (idx > 0 && g !== prevGroup) {
        if (prevGroup) y += groupFramePad;
        if (g) y += groupFramePad + groupLabelOffset;
      }
      pos.set(n.id, { x: columnStartX[ci], y, w });
      if (isCollapsed) collapsedSlot.set(g, y);
      y += nodeH + rowGap;
      prevGroup = g;
    });
    columnHeights[ci] = y;
  });

  const width =
    padX +
    columnWidths.reduce((acc, w) => acc + w, 0) +
    Math.max(0, columns.length - 1) * colGap +
    padX;
  const height = padY + Math.max(padY, ...columnHeights);

  const rawEdges: { src: string; dst: string; onFailure?: boolean }[] = [];
  for (const n of nodes) {
    for (const d of n.deps || []) {
      if (byID.has(d)) rawEdges.push({ src: d, dst: n.id });
    }
    if (n.on_failure_of && byID.has(n.on_failure_of)) {
      rawEdges.push({ src: n.on_failure_of, dst: n.id, onFailure: true });
    }
  }
  type CollapsedEdge =
    | {
        kind: "node";
        src: string;
        dst: string;
        onFailure?: boolean;
      }
    | {
        kind: "to-group";
        src: string;
        groupName: string;
        sampleDstStatus: RunNode | undefined;
      }
    | {
        kind: "from-group";
        groupName: string;
        dst: string;
      };
  const dstGroupOf = (id: string): string | null => {
    const n = byID.get(id);
    return n?.groups?.[0] || null;
  };
  const pass1: CollapsedEdge[] = [];
  type Bucket = { dsts: string[] };
  const toGroupBuckets = new Map<string, Bucket>();
  for (const e of rawEdges) {
    if (e.onFailure) {
      pass1.push({ kind: "node", src: e.src, dst: e.dst, onFailure: true });
      continue;
    }
    const g = dstGroupOf(e.dst);
    const srcInSameGroup = g && byID.get(e.src)?.groups?.includes(g);
    if (!g || srcInSameGroup) {
      pass1.push({ kind: "node", src: e.src, dst: e.dst });
      continue;
    }
    const key = `${e.src}::${g}`;
    let b = toGroupBuckets.get(key);
    if (!b) {
      b = { dsts: [] };
      toGroupBuckets.set(key, b);
    }
    b.dsts.push(e.dst);
  }
  for (const [key, b] of toGroupBuckets) {
    const [src, group] = key.split("::");
    if (b.dsts.length === 1) {
      pass1.push({ kind: "node", src, dst: b.dsts[0] });
    } else {
      pass1.push({
        kind: "to-group",
        src,
        groupName: group,
        sampleDstStatus: byID.get(b.dsts[0]),
      });
    }
  }
  const edges: CollapsedEdge[] = [];
  const fromGroupBuckets = new Map<string, string[]>();
  for (const e of pass1) {
    if (e.kind !== "node" || e.onFailure) {
      edges.push(e);
      continue;
    }
    const sg = byID.get(e.src)?.groups?.[0] || "";
    const dstInSameGroup = sg && byID.get(e.dst)?.groups?.includes(sg);
    if (!sg || dstInSameGroup) {
      edges.push(e);
      continue;
    }
    const key = `${sg}::${e.dst}`;
    const arr = fromGroupBuckets.get(key) ?? [];
    arr.push(e.src);
    fromGroupBuckets.set(key, arr);
  }
  for (const [key, srcs] of fromGroupBuckets) {
    const [group, dst] = key.split("::");
    if (srcs.length === 1) {
      edges.push({ kind: "node", src: srcs[0], dst });
    } else {
      edges.push({ kind: "from-group", groupName: group, dst });
    }
  }

  const groupFrames: {
    name: string;
    x: number;
    y: number;
    w: number;
    h: number;
  }[] = [];
  const byGroup = new Map<string, RunNode[]>();
  for (const n of nodes) {
    if (!n.groups || n.groups.length === 0) continue;
    for (const g of n.groups) {
      const arr = byGroup.get(g) ?? [];
      arr.push(n);
      byGroup.set(g, arr);
    }
  }
  for (const [name, members] of byGroup) {
    let minX = Infinity,
      minY = Infinity,
      maxX = -Infinity,
      maxY = -Infinity;
    for (const m of members) {
      const p = pos.get(m.id);
      if (!p) continue;
      if (p.x < minX) minX = p.x;
      if (p.y < minY) minY = p.y;
      if (p.x + p.w > maxX) maxX = p.x + p.w;
      if (p.y + nodeH > maxY) maxY = p.y + nodeH;
    }
    if (!isFinite(minX)) continue;
    groupFrames.push({
      name,
      x: minX - groupFramePad,
      y: minY - groupFramePad - groupLabelOffset,
      w: maxX - minX + groupFramePad * 2,
      h: maxY - minY + groupFramePad * 2 + groupLabelOffset,
    });
  }
  const groupFrameByName = new Map(groupFrames.map((g) => [g.name, g]));
  const collapsedGroupOf = (nodeID: string): string | null => {
    const n = byID.get(nodeID);
    if (!n?.groups) return null;
    for (const g of n.groups) {
      if (collapsedGroups.has(g) && groupFrameByName.has(g)) return g;
    }
    return null;
  };

  const stackedStepNode =
    selectedNode && (selectedNode.work?.steps?.length ?? 0) > 0
      ? selectedNode
      : null;

  return (
    <div className="flex flex-col gap-2">
      <div
        ref={dagRef}
        className="bg-[var(--surface)] border border-[var(--border)] rounded-lg p-2 overflow-x-auto"
      >
        <div className="flex items-center gap-2 px-1 pb-2 text-xs">
          <span className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)]">
            Nodes
          </span>
          <span className="text-[var(--muted)]">
            ({nodes.length} node{nodes.length === 1 ? "" : "s"})
          </span>
        </div>
        <svg
          width={width}
          height={height}
          style={{ minWidth: width, display: "block" }}
        >
          <defs>
            {


                                          }
            <linearGradient id="dynamic-pill-grad" x1="0" y1="0" x2="1" y2="0">
              <stop offset="0%" stopColor="#ffaf00" />
              <stop offset="20%" stopColor="#87d7ff" />
              <stop offset="40%" stopColor="#87d787" />
              <stop offset="60%" stopColor="#ff87d7" />
              <stop offset="80%" stopColor="#ff8700" />
              <stop offset="100%" stopColor="#af87d7" />
            </linearGradient>
          </defs>
          {groupFrames.map((g) => {
            const collapsed = collapsedGroups.has(g.name);
            const memberCount = byGroup.get(g.name)?.length ?? 0;
            return (
              <g key={`group-${g.name}`}>
                <rect
                  x={g.x}
                  y={g.y}
                  width={g.w}
                  height={g.h}
                  rx={8}
                  ry={8}
                  fill="rgba(56,189,248,0.05)"
                  stroke="rgba(56,189,248,0.55)"
                  strokeWidth={1.25}
                  strokeDasharray="5 3"
                />
                <g
                  onClick={() => toggleCollapsedGroup(g.name)}
                  style={{ cursor: "pointer" }}
                >
                  <rect
                    x={g.x}
                    y={g.y}
                    width={g.w}
                    height={collapsed ? g.h : 18}
                    fill="transparent"
                  />
                  <text
                    x={g.x + 10}
                    y={g.y + 12}
                    fill="rgba(165,243,252,0.95)"
                    fontSize={11}
                    fontWeight="bold"
                    fontFamily="ui-monospace, monospace"
                  >
                    {collapsed ? "▸" : "▾"} {g.name} ({memberCount} node
                    {memberCount === 1 ? "" : "s"})
                  </text>
                </g>
              </g>
            );
          })}
          {(() => {
            const resolveEnd = (
              kind: "node" | "group",
              id: string,
              side: "left" | "right",
            ): { x: number; y: number; key: string } | null => {
              if (kind === "node") {
                const cg = collapsedGroupOf(id);
                if (cg) {
                  const f = groupFrameByName.get(cg);
                  if (!f) return null;
                  return {
                    x: side === "left" ? f.x : f.x + f.w,
                    y: f.y + f.h / 2,
                    key: `g:${cg}`,
                  };
                }
                const p = pos.get(id);
                if (!p) return null;
                return {
                  x: side === "left" ? p.x : p.x + p.w,
                  y: p.y + nodeH / 2,
                  key: `n:${id}`,
                };
              }
              const f = groupFrameByName.get(id);
              if (!f) return null;
              return {
                x: side === "left" ? f.x : f.x + f.w,
                y: f.y + f.h / 2,
                key: `g:${id}`,
              };
            };
            const groupContainsSelected = (g: string): boolean =>
              !!selected && !!byID.get(selected)?.groups?.includes(g);
            const seen = new Set<string>();
            const paths: React.ReactElement[] = [];
            edges.forEach((e, i) => {
              let from: { x: number; y: number; key: string } | null;
              let to: { x: number; y: number; key: string } | null;
              let color: string;
              let dashed = false;
              let touched = false;
              if (e.kind === "to-group") {
                from = resolveEnd("node", e.src, "right");
                to = resolveEnd("group", e.groupName, "left");
                color = dagEdgeColor(e.sampleDstStatus);
                touched =
                  e.src === selected || groupContainsSelected(e.groupName);
              } else if (e.kind === "from-group") {
                from = resolveEnd("group", e.groupName, "right");
                to = resolveEnd("node", e.dst, "left");
                color = dagEdgeColor(byID.get(e.dst));
                touched =
                  e.dst === selected || groupContainsSelected(e.groupName);
              } else {
                from = resolveEnd("node", e.src, "right");
                to = resolveEnd("node", e.dst, "left");
                color = e.onFailure
                  ? "rgba(248,113,113,0.55)"
                  : dagEdgeColor(byID.get(e.dst));
                dashed = !!e.onFailure;
                touched = e.src === selected || e.dst === selected;
              }
              if (!from || !to) return;
              if (from.key === to.key) return;
              const dedupKey = `${from.key}->${to.key}${e.kind === "node" && (e as { onFailure?: boolean }).onFailure ? "*" : ""}`;
              if (seen.has(dedupKey)) return;
              seen.add(dedupKey);
              if (touched) color = "rgba(251,191,36,0.95)";
              const dx = Math.max(32, (to.x - from.x) * 0.4);
              paths.push(
                <path
                  key={i}
                  d={`M ${from.x} ${from.y} C ${from.x + dx} ${from.y}, ${to.x - dx} ${to.y}, ${to.x} ${to.y}`}
                  fill="none"
                  stroke={color}
                  strokeWidth={touched ? 2.25 : 1.5}
                  strokeDasharray={dashed ? "5 4" : undefined}
                />,
              );
            });
            return paths;
          })()}
          {nodes.map((n) => {
            const p = pos.get(n.id);
            if (!p) return null;
            if (collapsedGroupOf(n.id)) return null;
            const isSel = selected === n.id;
            const isFindHit = findMatched?.has(n.id) ?? false;
            const { fill, border } = dagNodeColors(n, isSel);
            return (
              <g
                key={n.id}
                data-node-id={n.id}
                transform={`translate(${p.x}, ${p.y})`}
                onMouseEnter={(e) => scheduleHover(n, e.clientX, e.clientY)}
                onMouseMove={(e) =>
                  setHover((prev) =>
                    prev && prev.node.id === n.id
                      ? { node: n, x: e.clientX, y: e.clientY }
                      : prev,
                  )
                }
                onMouseLeave={() => {
                  cancelHover();
                  setHover((prev) =>
                    prev && prev.node.id === n.id ? null : prev,
                  );
                }}
              >
                {isFindHit && (
                  <rect
                    x={-3}
                    y={-3}
                    width={p.w + 6}
                    height={nodeH + 6}
                    rx={8}
                    ry={8}
                    fill="none"
                    stroke="rgba(232,121,249,0.95)"
                    strokeWidth={2}
                    pointerEvents="none"
                  />
                )}
                <rect
                  width={p.w}
                  height={nodeH}
                  rx={6}
                  ry={6}
                  fill={fill}
                  stroke={border}
                  strokeWidth={isSel ? 2 : 1}
                />
                <g
                  onClick={() => onSelect(isSel ? null : n.id)}
                  style={{ cursor: "pointer" }}
                >
                  <rect width={p.w} height={nodeH} fill="transparent" />
                  <circle
                    cx={14}
                    cy={nodeH / 2}
                    r={4}
                    className={dagStatusClass(n, reusedNodeIDs?.has(n.id))}
                  />
                  <text
                    x={26}
                    y={nodeH / 2 + 4}
                    fill="currentColor"
                    fontSize={11}
                    fontFamily="ui-monospace, monospace"
                  >
                    {n.id}
                  </text>
                  {(n.work?.steps?.length ?? 0) > 0 && (
                    <StepProgressBar
                      steps={n.work!.steps!}
                      x={8}
                      y={nodeH - 10}
                      width={p.w - 16}
                      height={3}
                      onTip={(tip) => {
                        cancelHover();
                        setHover(null);
                        setChipHover(tip);
                      }}
                    />
                  )}
                </g>
                <text
                  x={p.w - 8}
                  y={nodeH / 2 + 4}
                  textAnchor="end"
                  fill="rgba(148,163,184,0.8)"
                  fontSize={10}
                  fontFamily="ui-monospace, monospace"
                >
                  {fmtMs(nodeDuration(n))}
                </text>
                {(() => {
                  const site = compactExecutionDisplay(n);
                  if (!site?.icon || !site.tooltip) return null;
                  const tipWidth = Math.min(270, Math.max(120, site.tooltip.length * 6.2 + 16));
                  return (
                    <g role="img" aria-label={site.tooltip} tabIndex={0} className="group" style={{ color: "#94a3b8" }}>
                      <title>{site.tooltip}</title>
                      <rect x={p.w - 22} y={1} width={18} height={18} fill="transparent" pointerEvents="all" />
                      <svg x={p.w - 20} y={3} width={14} height={14} viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                        <ExecutionIconPaths icon={site.icon} />
                      </svg>
                      <g className="pointer-events-none hidden group-hover:block group-focus:block">
                        <rect x={p.w - tipWidth} y={-31} width={tipWidth} height={22} rx={4} fill="#0f172a" stroke="#475569" />
                        <text x={p.w - tipWidth + 8} y={-16} fontSize={11} fill="#f1f5f9">{site.tooltip}</text>
                      </g>
                    </g>
                  );
                })()}
                {(() => {
                  type TopPill =
                    | { kind: "approval"; w: number }
                    | { kind: "reused"; w: number }
                    | { kind: "cached"; w: number };
                  const pills: TopPill[] = [];
                  if (n.approval) {
                    pills.push({ kind: "approval", w: approvalPillWidth(n) });
                  }
                  if (reusedNodeIDs?.has(n.id)) {
                    pills.push({ kind: "reused", w: REUSED_PILL_W });
                  }
                  if (n.outcome === "memoized") {
                    pills.push({ kind: "cached", w: CACHED_PILL_W });
                  }
                  if (pills.length === 0) return null;
                  const gap = 4;
                  const totalW =
                    pills.reduce((acc, p) => acc + p.w, 0) +
                    gap * (pills.length - 1);
                  let cursor = (p.w - totalW) / 2;
                  const out: React.ReactElement[] = [];
                  for (const pl of pills) {
                    const x = cursor;
                    cursor += pl.w + gap;
                    switch (pl.kind) {
                      case "approval":
                        out.push(
                          <ApprovalPill
                            key="approval"
                            n={n}
                            nodeW={p.w}
                            x={x}
                          />,
                        );
                        break;
                      case "reused":
                        out.push(<ReusedPill key="reused" nodeW={p.w} x={x} />);
                        break;
                      case "cached":
                        out.push(<CachedPill key="cached" nodeW={p.w} x={x} />);
                        break;
                    }
                  }
                  return out;
                })()}
                {(() => {
                  const annos = collectNodeAnnotations(n);
                  if (annos.length === 0) return null;
                  const text = `${annos.length} annotation${annos.length === 1 ? "" : "s"}\n${annos.map((a) => (a.stepID ? `${a.stepID} › ${a.text}` : a.text)).join("\n")}`;
                  return (
                    <NodeBadge
                      x={6}
                      y={nodeH - 6}
                      width={22}
                      label={`${annos.length}`}
                      fill="rgba(34,211,238,0.95)"
                      onMouseEnter={(e) =>
                        setChipHover({ text, x: e.clientX, y: e.clientY })
                      }
                      onMouseMove={(e) =>
                        setChipHover({ text, x: e.clientX, y: e.clientY })
                      }
                      onMouseLeave={() => setChipHover(null)}
                    />
                  );
                })()}
                {(() => {
                  const stepCount = n.work?.steps?.length ?? 0;
                  const hasError = !!n.error || !!n.failure_reason;
                  if (stepCount === 0 && !hasError) return null;
                  let cursor = p.w - 6;
                  const elems: React.ReactElement[] = [];
                  if (stepCount > 0) {
                    const label = `${stepCount}`;
                    const w = Math.max(20, 10 + label.length * 6);
                    cursor -= w;
                    const tip = `${stepCount} step${stepCount === 1 ? "" : "s"} · select node to view`;
                    elems.push(
                      <NodeBadge
                        key="step-count"
                        x={cursor}
                        y={nodeH - 6}
                        width={w}
                        label={label}
                        fill="rgba(148,163,184,0.95)"
                        cursor="pointer"
                        onClick={() => {
                          const isSel = selected === n.id;
                          onSelect(isSel ? null : n.id);
                        }}
                        onMouseEnter={(e) =>
                          setChipHover({
                            text: tip,
                            x: e.clientX,
                            y: e.clientY,
                          })
                        }
                        onMouseMove={(e) =>
                          setChipHover({
                            text: tip,
                            x: e.clientX,
                            y: e.clientY,
                          })
                        }
                        onMouseLeave={() => setChipHover(null)}
                      />,
                    );
                    cursor -= 4;
                  }
                  if (hasError) {
                    const w = 18;
                    cursor -= w;
                    const text = stripAnsi(n.error ?? "") || n.failure_reason || "";
                    elems.push(
                      <NodeBadge
                        key="error"
                        x={cursor}
                        y={nodeH - 6}
                        width={w}
                        label="!"
                        fill="rgba(248,113,113,0.95)"
                        onMouseEnter={(e) =>
                          setChipHover({ text, x: e.clientX, y: e.clientY })
                        }
                        onMouseMove={(e) =>
                          setChipHover({ text, x: e.clientX, y: e.clientY })
                        }
                        onMouseLeave={() => setChipHover(null)}
                      />,
                    );
                  }
                  return <>{elems}</>;
                })()}
                {n.outcome === "skipped" && (
                  <NodeBadge
                    x={p.w / 2 - 26}
                    y={nodeH - 6}
                    width={52}
                    label="SKIPPED"
                    fill="rgba(148,163,184,0.95)"
                    title="skipped"
                  />
                )}
              </g>
            );
          })}
        </svg>
        {hover && <DagNodeTooltip node={hover.node} x={hover.x} y={hover.y} />}
        {chipHover &&
          (() => {
            const w = typeof window === "undefined" ? 1920 : window.innerWidth;
            const alignRight = chipHover.x > w - 360;
            const style: React.CSSProperties = {
              position: "fixed",
              top: chipHover.y + 14,
              zIndex: 100,
              pointerEvents: "none",
              maxWidth: "min(90vw, 360px)",
              whiteSpace: "pre-wrap",
            };
            if (alignRight) style.right = w - chipHover.x + 14;
            else style.left = chipHover.x + 14;
            return (
              <div
                style={style}
                className="bg-[#1e293b] border border-[var(--border)] rounded px-2 py-1 text-[10px] font-mono text-[var(--foreground)] shadow-lg break-words"
              >
                {chipHover.text}
              </div>
            );
          })()}
      </div>
      {stackedStepNode && (
        <StepDag
          node={stackedStepNode}
          nodeW={nodeW}
          nodeH={nodeH}
          colGap={colGap}
          rowGap={rowGap}
          padX={padX}
          padY={padY}
          selectedStep={selectedStep}
          onSelectStep={(stepId) => onSelectStep(stackedStepNode.id, stepId)}
          findMatchedSteps={findMatchedSteps}
        />
      )}
    </div>
  );
}

function stepColorFor(id: string): { fill: string; stroke: string } {
  const palette = [
    { fill: "rgba(56,189,248,0.18)", stroke: "rgba(56,189,248,0.9)" },
    { fill: "rgba(167,139,250,0.18)", stroke: "rgba(167,139,250,0.9)" },
    { fill: "rgba(244,114,182,0.18)", stroke: "rgba(244,114,182,0.9)" },
    { fill: "rgba(34,197,94,0.18)", stroke: "rgba(34,197,94,0.9)" },
    { fill: "rgba(251,191,36,0.18)", stroke: "rgba(251,191,36,0.9)" },
    { fill: "rgba(96,165,250,0.18)", stroke: "rgba(96,165,250,0.9)" },
    { fill: "rgba(248,113,113,0.18)", stroke: "rgba(248,113,113,0.9)" },
  ];
  let h = 0;
  for (let i = 0; i < id.length; i++) h = (h * 31 + id.charCodeAt(i)) | 0;
  return palette[Math.abs(h) % palette.length];
}

function stepStatusColors(
  status?: "passed" | "failed" | "cancelled" | "running" | "skipped",
): {
  fill: string;
  border: string;
} {
  switch (status) {
    case "passed":
      return { fill: "rgba(34,197,94,0.10)", border: "rgba(74,222,128,0.45)" };
    case "failed":
      return { fill: "rgba(239,68,68,0.12)", border: "rgba(248,113,113,0.55)" };
    case "cancelled":
      return { fill: "rgba(251,191,36,0.10)", border: "rgba(251,191,36,0.50)" };
    case "running":
      return {
        fill: "rgba(99,102,241,0.12)",
        border: "rgba(129,140,248,0.55)",
      };
    case "skipped":
      return {
        fill: "rgba(148,163,184,0.04)",
        border: "rgba(148,163,184,0.25)",
      };
    default:
      return {
        fill: "rgba(100,116,139,0.08)",
        border: "rgba(100,116,139,0.30)",
      };
  }
}

function StepDag({
  node,
  nodeW,
  nodeH,
  colGap,
  rowGap,
  padX,
  padY,
  onBack,
  selectedStep,
  onSelectStep,
  findMatchedSteps,
}: {
  node: RunNode;
  nodeW: number;
  nodeH: number;
  colGap: number;
  rowGap: number;
  padX: number;
  padY: number;
  onBack?: () => void;
  selectedStep?: string | null;
  onSelectStep?: (stepId: string | null) => void;
  findMatchedSteps?: Set<string>;
}) {
  const stepDagRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!selectedStep) return;
    requestAnimationFrame(() => {
      const el = stepDagRef.current?.querySelector(
        `[data-step-id="${selectedStep}"]`,
      ) as SVGGElement | null;
      el?.scrollIntoView({
        behavior: "smooth",
        block: "nearest",
        inline: "nearest",
      });
    });
  }, [selectedStep]);
  const [hover, setHover] = useState<{
    step: NodeWorkStep;
    x: number;
    y: number;
  } | null>(null);
  const hoverTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const cancelStepHover = () => {
    if (hoverTimer.current !== null) {
      clearTimeout(hoverTimer.current);
      hoverTimer.current = null;
    }
  };
  const scheduleStepHover = (s: NodeWorkStep, x: number, y: number) => {
    cancelStepHover();
    hoverTimer.current = setTimeout(() => {
      setHover({ step: s, x, y });
      hoverTimer.current = null;
    }, 500);
  };
  useEffect(() => () => cancelStepHover(), []);
  const steps = node.work?.steps ?? [];
  const byId = new Map(steps.map((s) => [s.id, s]));
  const level = new Map<string, number>();
  const resolve = (id: string): number => {
    const cached = level.get(id);
    if (cached !== undefined) return cached;
    const s = byId.get(id);
    if (!s || !s.needs || s.needs.length === 0) {
      level.set(id, 0);
      return 0;
    }
    level.set(id, 0);
    let l = 0;
    for (const d of s.needs) if (byId.has(d)) l = Math.max(l, resolve(d) + 1);
    level.set(id, l);
    return l;
  };
  for (const s of steps) resolve(s.id);
  const stepGroupOf = new Map<string, string>();
  const stepGroups = node.work?.step_groups ?? [];
  for (const g of stepGroups) {
    if (!g.name) continue;
    for (const m of g.members) {
      if (!stepGroupOf.has(m)) stepGroupOf.set(m, g.name);
    }
  }
  const cols: NodeWorkStep[][] = [];
  for (const s of steps) {
    const l = level.get(s.id) ?? 0;
    if (!cols[l]) cols[l] = [];
    cols[l].push(s);
  }
  const stepOrder = new Map(steps.map((s, i) => [s.id, i]));
  const stepClusterKey = (s: NodeWorkStep): string =>
    stepGroupOf.get(s.id) || `:${s.id}`;
  for (const col of cols) {
    if (!col) continue;
    const anchor = new Map<string, number>();
    for (const s of col) {
      const k = stepClusterKey(s);
      const idx = stepOrder.get(s.id) ?? 0;
      const cur = anchor.get(k);
      if (cur === undefined || idx < cur) anchor.set(k, idx);
    }
    col.sort((a, b) => {
      const ka = stepClusterKey(a);
      const kb = stepClusterKey(b);
      if (ka !== kb) {
        return (anchor.get(ka) ?? 0) - (anchor.get(kb) ?? 0);
      }
      return (stepOrder.get(a.id) ?? 0) - (stepOrder.get(b.id) ?? 0);
    });
  }
  const groupFramePad = 8;
  const groupLabelOffset = 14;
  const pos = new Map<string, { x: number; y: number }>();
  const colMaxY: number[] = [];
  cols.forEach((col, ci) => {
    if (!col) return;
    let y = padY;
    let prevGroup: string | null = null;
    col.forEach((s, idx) => {
      const g = stepGroupOf.get(s.id) || "";
      if (idx > 0 && g !== prevGroup) {
        if (prevGroup) y += groupFramePad;
        if (g) y += groupFramePad + groupLabelOffset;
      }
      pos.set(s.id, {
        x: padX + ci * (nodeW + colGap),
        y,
      });
      y += nodeH + rowGap;
      prevGroup = g;
    });
    colMaxY[ci] = y;
  });
  const width =
    padX * 2 +
    Math.max(1, cols.length) * nodeW +
    Math.max(0, cols.length - 1) * colGap;
  const height = padY + Math.max(padY, ...colMaxY);

  const stepGroupFrames: {
    name: string;
    accent: string;
    x: number;
    y: number;
    w: number;
    h: number;
  }[] = [];
  for (const g of stepGroups) {
    if (!g.name || g.members.length === 0) continue;
    let minX = Infinity,
      minY = Infinity,
      maxX = -Infinity,
      maxY = -Infinity;
    for (const m of g.members) {
      const p = pos.get(m);
      if (!p) continue;
      if (p.x < minX) minX = p.x;
      if (p.y < minY) minY = p.y;
      if (p.x + nodeW > maxX) maxX = p.x + nodeW;
      if (p.y + nodeH > maxY) maxY = p.y + nodeH;
    }
    if (!isFinite(minX)) continue;
    stepGroupFrames.push({
      name: g.name,
      accent: stepColorFor(g.name).stroke,
      x: minX - groupFramePad,
      y: minY - groupFramePad - groupLabelOffset,
      w: maxX - minX + groupFramePad * 2,
      h: maxY - minY + groupFramePad * 2 + groupLabelOffset,
    });
  }
  const stepGroupFrameByName = new Map(stepGroupFrames.map((f) => [f.name, f]));
  type StepEdge =
    | { kind: "step"; src: string; dst: string }
    | { kind: "to-group"; src: string; groupName: string }
    | { kind: "from-group"; groupName: string; dst: string };
  const rawStepEdges: { src: string; dst: string }[] = [];
  for (const s of steps) {
    for (const d of s.needs ?? []) {
      if (byId.has(d)) rawStepEdges.push({ src: d, dst: s.id });
    }
  }
  const pass1Step: StepEdge[] = [];
  const toGroupStepBuckets = new Map<string, string[]>();
  for (const e of rawStepEdges) {
    const g = stepGroupOf.get(e.dst);
    const srcGroup = stepGroupOf.get(e.src);
    if (!g || srcGroup === g) {
      pass1Step.push({ kind: "step", src: e.src, dst: e.dst });
      continue;
    }
    const key = `${e.src}::${g}`;
    const arr = toGroupStepBuckets.get(key) ?? [];
    arr.push(e.dst);
    toGroupStepBuckets.set(key, arr);
  }
  for (const [key, dsts] of toGroupStepBuckets) {
    const [src, group] = key.split("::");
    if (dsts.length === 1) {
      pass1Step.push({ kind: "step", src, dst: dsts[0] });
    } else {
      pass1Step.push({ kind: "to-group", src, groupName: group });
    }
  }
  const stepEdges: StepEdge[] = [];
  const fromGroupStepBuckets = new Map<string, string[]>();
  for (const e of pass1Step) {
    if (e.kind !== "step") {
      stepEdges.push(e);
      continue;
    }
    const sg = stepGroupOf.get(e.src);
    const dg = stepGroupOf.get(e.dst);
    if (!sg || sg === dg) {
      stepEdges.push(e);
      continue;
    }
    const key = `${sg}::${e.dst}`;
    const arr = fromGroupStepBuckets.get(key) ?? [];
    arr.push(e.src);
    fromGroupStepBuckets.set(key, arr);
  }
  for (const [key, srcs] of fromGroupStepBuckets) {
    const [group, dst] = key.split("::");
    if (srcs.length === 1) {
      stepEdges.push({ kind: "step", src: srcs[0], dst });
    } else {
      stepEdges.push({ kind: "from-group", groupName: group, dst });
    }
  }

  return (
    <div
      ref={stepDagRef}
      className="bg-[var(--surface)] border border-[var(--border)] rounded-lg p-2 overflow-x-auto"
    >
      <div className="relative flex items-center gap-2 px-1 pb-2 text-xs">
        {onBack && (
          <button
            onClick={onBack}
            className="px-2 py-1 rounded border border-[var(--border)] text-[var(--muted)] hover:text-[var(--foreground)] hover:border-[var(--foreground)] transition-colors"
          >
            ← back to run
          </button>
        )}
        <span className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)]">
          Steps
        </span>
        <span className="text-[var(--muted)]">
          ({steps.length} step{steps.length === 1 ? "" : "s"})
        </span>
        <span className="absolute left-1/2 -translate-x-1/2 font-mono text-violet-300 pointer-events-none">
          {node.id}
        </span>
      </div>
      {(() => {
        const rows = collectNodeAnnotations(node);
        if (rows.length === 0) return null;
        return (
          <div className="mb-2 border border-[var(--border)] rounded p-2 bg-[#0d1117]">
            <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--muted)] mb-1">
              Annotations ({rows.length})
            </div>
            <ul className="flex flex-col gap-0.5">
              {rows.map((r, i) => (
                <li
                  key={i}
                  className="font-mono text-[11px] text-[var(--foreground)] flex items-start gap-1.5"
                >
                  {r.stepID && (
                    <>
                      <span
                        className="text-violet-300 shrink-0"
                        title={`step ${r.stepID}`}
                      >
                        {r.stepID}
                      </span>
                      <span className="text-[var(--muted)] shrink-0">›</span>
                    </>
                  )}
                  {!r.stepID && (
                    <span className="text-cyan-300 shrink-0">›</span>
                  )}
                  <span className="whitespace-pre-wrap break-words">
                    {r.text}
                  </span>
                </li>
              ))}
            </ul>
          </div>
        );
      })()}
      {steps.length === 0 ? (
        <div className="px-1 py-4 text-sm text-[var(--muted)]">
          This node has no inner steps.
        </div>
      ) : (
        <svg
          width={width}
          height={height}
          style={{ minWidth: width, display: "block" }}
        >
          {stepGroupFrames.map((g) => (
            <g key={`stepgroup-${g.name}`}>
              <rect
                x={g.x}
                y={g.y}
                width={g.w}
                height={g.h}
                rx={8}
                ry={8}
                fill="rgba(56,189,248,0.05)"
                stroke={g.accent}
                strokeWidth={1.25}
                strokeDasharray="5 3"
              />
              <text
                x={g.x + 10}
                y={g.y + 12}
                fill="rgba(165,243,252,0.95)"
                fontSize={11}
                fontWeight="bold"
                fontFamily="ui-monospace, monospace"
              >
                {g.name}
              </text>
            </g>
          ))}
          {stepEdges.map((e, i) => {
            let x1: number, y1: number, x2: number, y2: number;
            let touched = false;
            const stepInGroup = (g: string): boolean =>
              !!selectedStep && stepGroupOf.get(selectedStep) === g;
            if (e.kind === "to-group") {
              const a = pos.get(e.src);
              const frame = stepGroupFrameByName.get(e.groupName);
              if (!a || !frame) return null;
              x1 = a.x + nodeW;
              y1 = a.y + nodeH / 2;
              x2 = frame.x;
              y2 = frame.y + frame.h / 2;
              touched = e.src === selectedStep || stepInGroup(e.groupName);
            } else if (e.kind === "from-group") {
              const frame = stepGroupFrameByName.get(e.groupName);
              const b = pos.get(e.dst);
              if (!frame || !b) return null;
              x1 = frame.x + frame.w;
              y1 = frame.y + frame.h / 2;
              x2 = b.x;
              y2 = b.y + nodeH / 2;
              touched = e.dst === selectedStep || stepInGroup(e.groupName);
            } else {
              const a = pos.get(e.src);
              const b = pos.get(e.dst);
              if (!a || !b) return null;
              x1 = a.x + nodeW;
              y1 = a.y + nodeH / 2;
              x2 = b.x;
              y2 = b.y + nodeH / 2;
              touched = e.src === selectedStep || e.dst === selectedStep;
            }
            const dx = Math.max(16, Math.abs(x2 - x1) / 2);
            return (
              <path
                key={i}
                d={`M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`}
                fill="none"
                stroke={
                  touched ? "rgba(251,191,36,0.95)" : "rgba(148,163,184,0.55)"
                }
                strokeWidth={touched ? 2.25 : 1.25}
              />
            );
          })}
          {steps.map((s) => {
            const p = pos.get(s.id);
            if (!p) return null;
            const status = s.status;
            const { fill, border } = stepStatusColors(status);
            const isSel = selectedStep === s.id;
            const isFindHit =
              !isSel && (findMatchedSteps?.has(`${node.id}::${s.id}`) ?? false);
            const dotClass =
              status === "failed"
                ? "fill-red-400"
                : status === "running"
                  ? "fill-indigo-400 animate-pulse"
                  : status === "passed"
                    ? "fill-green-400"
                    : status === "skipped"
                      ? "fill-slate-400"
                      : "fill-slate-600";
            return (
              <g
                key={s.id}
                data-step-id={s.id}
                transform={`translate(${p.x}, ${p.y})`}
                onClick={() => onSelectStep?.(isSel ? null : s.id)}
                onMouseEnter={(e) => scheduleStepHover(s, e.clientX, e.clientY)}
                onMouseMove={(e) =>
                  setHover((prev) =>
                    prev && prev.step.id === s.id
                      ? { step: s, x: e.clientX, y: e.clientY }
                      : prev,
                  )
                }
                onMouseLeave={() => {
                  cancelStepHover();
                  setHover((prev) =>
                    prev && prev.step.id === s.id ? null : prev,
                  );
                }}
                style={{ cursor: onSelectStep ? "pointer" : undefined }}
              >
                <rect
                  width={nodeW}
                  height={nodeH}
                  rx={6}
                  ry={6}
                  fill={fill}
                  stroke={isSel ? "rgba(251,191,36,0.95)" : border}
                  strokeWidth={isSel ? 2 : 1.5}
                />
                {isFindHit && (
                  <rect
                    x={-3}
                    y={-3}
                    width={nodeW + 6}
                    height={nodeH + 6}
                    rx={8}
                    ry={8}
                    fill="none"
                    stroke="rgba(232,121,249,0.95)"
                    strokeWidth={2}
                    pointerEvents="none"
                  />
                )}
                <circle cx={14} cy={nodeH / 2} r={4} className={dotClass} />
                <text
                  x={26}
                  y={nodeH / 2 + 4}
                  fill="currentColor"
                  fontSize={11}
                  fontFamily="ui-monospace, monospace"
                >
                  {truncate(s.id, 18)}
                </text>
                {(() => {
                  let ms = s.duration_ms ?? 0;
                  if (!ms && status === "running" && hasTimestamp(s.started_at)) {
                    ms = Math.max(
                      0,
                      Date.now() - new Date(s.started_at).getTime(),
                    );
                  }
                  if (!ms) return null;
                  return (
                    <text
                      x={nodeW - 8}
                      y={nodeH / 2 + 4}
                      textAnchor="end"
                      fill="rgba(148,163,184,0.85)"
                      fontSize={10}
                      fontFamily="ui-monospace, monospace"
                    >
                      {fmtMs(ms)}
                    </text>
                  );
                })()}
                {(() => {
                  const badges: {
                    label: string;
                    fill: string;
                  }[] = [];
                  if (s.is_result)
                    badges.push({
                      label: "★ result",
                      fill: "rgba(74,222,128,0.95)",
                    });
                  if (s.has_skip_if)
                    badges.push({
                      label: "skipIf",
                      fill: "rgba(251,191,36,0.95)",
                    });
                  let rightEdge = nodeW - 6;
                  return badges.map((b, bi) => {
                    const w = 10 + b.label.length * 6;
                    rightEdge -= w + (bi > 0 ? 4 : 0);
                    return (
                      <NodeBadge
                        key={b.label}
                        x={rightEdge}
                        y={-7}
                        width={w}
                        label={b.label}
                        fill={b.fill}
                      />
                    );
                  });
                })()}
                {(s.annotations?.length ?? 0) > 0 &&
                  (() => {
                    const count = s.annotations!.length;
                    const title = `${count} annotation${count === 1 ? "" : "s"}\n${s.annotations!.join("\n")}`;
                    const label = `${count}`;
                    const w = Math.max(22, 10 + label.length * 6);
                    return (
                      <NodeBadge
                        x={6}
                        y={nodeH - 7}
                        width={w}
                        label={label}
                        fill="rgba(34,211,238,0.95)"
                        title={title}
                      />
                    );
                  })()}
              </g>
            );
          })}
        </svg>
      )}
      {hover && <StepTooltip step={hover.step} x={hover.x} y={hover.y} />}
    </div>
  );
}

function StepTooltip({
  step,
  x,
  y,
}: {
  step: NodeWorkStep;
  x: number;
  y: number;
}) {
  const status = step.status || "pending";
  const now = useCurrentTime(status === "running");
  const dot =
    status === "passed"
      ? "bg-green-400"
      : status === "failed"
        ? "bg-red-400"
        : status === "cancelled"
          ? "bg-amber-400"
          : status === "running"
            ? "bg-indigo-400 animate-pulse"
            : status === "skipped"
              ? "bg-slate-400"
              : "bg-slate-600";
  let dur = step.duration_ms ?? 0;
  if (!dur && status === "running" && hasTimestamp(step.started_at)) {
    dur = Math.max(0, now - new Date(step.started_at).getTime());
  }
  const alignRight = x > window.innerWidth - 280;
  const style: React.CSSProperties = {
    position: "fixed",
    top: y + 14,
    left: alignRight ? undefined : x + 14,
    right: alignRight ? window.innerWidth - x + 14 : undefined,
    zIndex: 100,
    pointerEvents: "none",
  };
  const badges: { label: string; cls: string }[] = [];
  if (step.is_result)
    badges.push({ label: "result", cls: "bg-green-500/20 text-green-300" });
  if (step.has_skip_if)
    badges.push({ label: "skipIf", cls: "bg-amber-500/20 text-amber-300" });
  return (
    <div style={style}>
      <div className="bg-[#1e293b] border border-[var(--border)] rounded-lg px-3 py-2 text-xs shadow-xl min-w-[220px] max-w-sm">
        <div className="flex items-center gap-2 mb-1">
          <span className={`w-2 h-2 rounded-full shrink-0 ${dot}`} />
          <span className="font-mono font-bold">{step.id}</span>
        </div>
        <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-[11px]">
          <span className="text-[var(--muted)]">State:</span>
          <span className="font-mono">{status}</span>
          {dur > 0 && (
            <>
              <span className="text-[var(--muted)]">Duration:</span>
              <span className="font-mono">{fmtMs(dur)}</span>
            </>
          )}
          {step.needs && step.needs.length > 0 && (
            <>
              <span className="text-[var(--muted)]">Needs:</span>
              <span className="font-mono">{step.needs.join(", ")}</span>
            </>
          )}
          {(step.annotations?.length ?? 0) > 0 && (
            <>
              <span className="text-[var(--muted)]">Annotations:</span>
              <span className="font-mono whitespace-pre-wrap">
                {step.annotations!.join("\n")}
              </span>
            </>
          )}
        </div>
        {badges.length > 0 && (
          <div className="flex flex-wrap gap-1 mt-2">
            {badges.map((b) => (
              <span
                key={b.label}
                className={`px-1.5 py-0.5 rounded text-[9px] font-bold uppercase tracking-wider ${b.cls}`}
              >
                {b.label}
              </span>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}

function DagNodeTooltip({
  node,
  x,
  y,
}: {
  node: RunNode;
  x: number;
  y: number;
}) {
  const state = node.outcome || node.status;
  const attempts = executionAttempts(node);
  const execution = executionDisplay(attempts.at(-1));
  const alignRight = x > window.innerWidth - 280;
  const style: React.CSSProperties = {
    position: "fixed",
    top: y + 14,
    left: alignRight ? undefined : x + 14,
    right: alignRight ? window.innerWidth - x + 14 : undefined,
    zIndex: 100,
    pointerEvents: "none",
  };
  const badges: { label: string; cls: string }[] = [];
  if (node.approval)
    badges.push({
      label: "approval gate",
      cls: "bg-yellow-500/20 text-yellow-300",
    });
  if (node.on_failure_of)
    badges.push({ label: "on failure", cls: "bg-red-500/20 text-red-300" });
  return (
    <div style={style}>
      <div className="bg-[#1e293b] border border-[var(--border)] rounded-lg px-3 py-2 text-xs shadow-xl min-w-[220px] max-w-sm">
        <div className="flex items-center gap-2 mb-1">
          <span
            className={`w-2 h-2 rounded-full shrink-0 ${outcomeDot(node.outcome, node.status)}`}
          />
          <span className="font-mono font-bold">{node.id}</span>
        </div>
        <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-[11px]">
          <span className="text-[var(--muted)]">State:</span>
          <span className="font-mono">{state || "pending"}</span>
          <span className="text-[var(--muted)]">Duration:</span>
          <span className="font-mono">{fmtMs(nodeDuration(node))}</span>
          {(execution.tooltip || execution.executorLabel !== "Executor unknown") && (
            <>
              <span className="text-[var(--muted)]">Execution:</span>
              <span className="font-mono">
                {execution.tooltip || execution.executorLabel}
              </span>
            </>
          )}
          {node.groups && node.groups.length > 0 && (
            <>
              <span className="text-[var(--muted)]">
                {node.groups.length === 1 ? "Group:" : "Groups:"}
              </span>
              <span className="font-mono">{node.groups.join(", ")}</span>
            </>
          )}
          {node.on_failure_of && (
            <>
              <span className="text-[var(--muted)]">Fires on fail of:</span>
              <span className="font-mono">{node.on_failure_of}</span>
            </>
          )}
          {node.deps && node.deps.length > 0 && (
            <>
              <span className="text-[var(--muted)]">Deps:</span>
              <span className="font-mono">{node.deps.join(", ")}</span>
            </>
          )}
          {node.failure_reason && (
            <>
              <span className="text-[var(--muted)]">Fail reason:</span>
              <span className="font-mono text-red-300">
                {node.failure_reason}
              </span>
            </>
          )}
        </div>
        {badges.length > 0 && (
          <div className="flex flex-wrap gap-1 mt-2">
            {badges.map((b) => (
              <span
                key={b.label}
                className={`px-1.5 py-0.5 rounded text-[9px] font-bold uppercase tracking-wider ${b.cls}`}
              >
                {b.label}
              </span>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}

function NodeBadge({
  x,
  y,
  width,
  label,
  fill,
  fg = "rgba(15,15,15,0.95)",
  title,
  cursor,
  onMouseEnter,
  onMouseMove,
  onMouseLeave,
  onClick,
}: {
  x: number;
  y: number;
  width: number;
  label: string;
  fill: string;
  fg?: string;
  title?: string;
  cursor?: "pointer";
  onMouseEnter?: React.MouseEventHandler<SVGGElement>;
  onMouseMove?: React.MouseEventHandler<SVGGElement>;
  onMouseLeave?: React.MouseEventHandler<SVGGElement>;
  onClick?: React.MouseEventHandler<SVGGElement>;
}) {
  const h = 15;
  return (
    <g
      onMouseEnter={onMouseEnter}
      onMouseMove={onMouseMove}
      onMouseLeave={onMouseLeave}
      onClick={onClick}
      style={cursor ? { cursor } : undefined}
    >
      {title ? <title>{title}</title> : null}
      <rect
        x={x}
        y={y}
        width={width}
        height={h}
        rx={h / 2}
        ry={h / 2}
        fill={fill}
      />
      <text
        x={x + width / 2}
        y={y + h / 2 + 3.5}
        textAnchor="middle"
        fill={fg}
        fontSize={10}
        fontWeight={700}
        fontFamily="ui-sans-serif, system-ui, sans-serif"
        style={{ letterSpacing: "0.4px" }}
      >
        {label}
      </text>
    </g>
  );
}


function approvalPillWidth(n: RunNode): number {
  const { label } = approvalPillVisuals(n);
  return label === "AWAITING" ? 60 : label === "APPROVAL" ? 58 : 64;
}
function ApprovalPill({
  n,
  nodeW,
  x: xOverride,
}: {
  n: RunNode;
  nodeW: number;
  x?: number;
}) {
  const { label, fill, pulse } = approvalPillVisuals(n);
  const pillW = approvalPillWidth(n);
  const pillH = 15;
  const x = xOverride ?? (nodeW - pillW) / 2;
  const y = -6;
  return (
    <g style={{ pointerEvents: "none" }}>
      <rect
        x={x}
        y={y}
        width={pillW}
        height={pillH}
        rx={pillH / 2}
        ry={pillH / 2}
        fill={fill}
        className={pulse ? "animate-pulse" : undefined}
      />
      <text
        x={x + pillW / 2}
        y={y + pillH / 2 + 3.5}
        textAnchor="middle"
        fill="rgba(15,15,15,0.95)"
        fontSize={10}
        fontWeight={700}
        fontFamily="ui-sans-serif, system-ui, sans-serif"
        style={{ letterSpacing: "0.5px" }}
      >
        {label}
      </text>
    </g>
  );
}

function approvalPillVisuals(n: RunNode): {
  label: string;
  fill: string;
  pulse: boolean;
} {
  if (n.status === "approval_pending") {
    return { label: "AWAITING", fill: "rgba(250,204,21,0.95)", pulse: true };
  }
  if (n.outcome) {
    switch (n.outcome) {
      case "success":
      case "memoized":
        return {
          label: "APPROVED",
          fill: "rgba(74,222,128,0.95)",
          pulse: false,
        };
      case "failed":
      case "cancelled":
      case "skipped":
        return {
          label: "DENIED",
          fill: "rgba(248,113,113,0.95)",
          pulse: false,
        };
    }
  }
  return { label: "APPROVAL", fill: "rgba(148,163,184,0.75)", pulse: false };
}


const REUSED_PILL_W = 52;
function ReusedPill({ nodeW, x: xOverride }: { nodeW: number; x?: number }) {
  const pillW = REUSED_PILL_W;
  const pillH = 15;
  const x = xOverride ?? (nodeW - pillW) / 2;
  const y = -6;
  return (
    <g style={{ pointerEvents: "none" }}>
      <rect
        x={x}
        y={y}
        width={pillW}
        height={pillH}
        rx={pillH / 2}
        ry={pillH / 2}
        fill="rgba(52,211,153,0.95)"
      />
      <text
        x={x + pillW / 2}
        y={y + pillH / 2 + 3.5}
        textAnchor="middle"
        fill="rgba(8,28,20,0.95)"
        fontSize={10}
        fontWeight={700}
        fontFamily="ui-sans-serif, system-ui, sans-serif"
        style={{ letterSpacing: "0.5px" }}
      >
        REUSED
      </text>
    </g>
  );
}

const CACHED_PILL_W = 52;
function CachedPill({ nodeW, x: xOverride }: { nodeW: number; x?: number }) {
  const pillW = CACHED_PILL_W;
  const pillH = 15;
  const x = xOverride ?? (nodeW - pillW) / 2;
  const y = -6;
  return (
    <g style={{ pointerEvents: "none" }}>
      <rect
        x={x}
        y={y}
        width={pillW}
        height={pillH}
        rx={pillH / 2}
        ry={pillH / 2}
        fill="rgba(167,139,250,0.95)"
      />
      <text
        x={x + pillW / 2}
        y={y + pillH / 2 + 3.5}
        textAnchor="middle"
        fill="rgba(20,15,30,0.95)"
        fontSize={10}
        fontWeight={700}
        fontFamily="ui-sans-serif, system-ui, sans-serif"
        style={{ letterSpacing: "0.5px" }}
      >
        CACHED
      </text>
    </g>
  );
}


function truncate(s: string, n: number): string {
  return s.length <= n ? s : s.slice(0, n - 1) + "…";
}

function waterFill(items: string[], total: number): string[] {
  const n = items.length;
  const lengths = items.map((s) => s.length);
  const assigned = new Array<number>(n).fill(0);
  let active = lengths.map((_, i) => i).filter((i) => lengths[i] > 0);
  let remaining = total;
  while (active.length > 0 && remaining > 0) {
    const share = remaining / active.length;
    const stillActive: number[] = [];
    let used = 0;
    for (const i of active) {
      const want = lengths[i] - assigned[i];
      const give = Math.min(want, share);
      assigned[i] += give;
      used += give;
      if (assigned[i] < lengths[i]) stillActive.push(i);
    }
    remaining -= used;
    if (stillActive.length === active.length) break;
    active = stillActive;
  }
  return items.map((s, i) => {
    const cap = Math.max(1, Math.floor(assigned[i]));
    return s.length <= cap ? s : s.slice(0, cap - 1) + "…";
  });
}

function dagEdgeColor(dst?: RunNode): string {
  if (!dst) return "rgba(107,114,128,0.35)";
  const k = dst.outcome || dst.status;
  switch (k) {
    case "success":
      return "rgba(74,222,128,0.45)";
    case "failed":
      return "rgba(248,113,113,0.5)";
    case "running":
    case "claimed":
      return "rgba(129,140,248,0.5)";
    case "cancelled":
      return "rgba(148,163,184,0.4)";
    case "approval_pending":
      return "rgba(250,204,21,0.6)";
    default:
      return "rgba(148,163,184,0.35)";
  }
}

function dagNodeColors(
  n: RunNode,
  isSelected: boolean,
): { fill: string; border: string } {
  const k = n.outcome || n.status;
  let fill = "rgba(100,116,139,0.08)";
  let border = "rgba(100,116,139,0.30)";
  switch (k) {
    case "success":
      fill = "rgba(34,197,94,0.10)";
      border = "rgba(74,222,128,0.45)";
      break;
    case "failed":
      fill = "rgba(239,68,68,0.12)";
      border = "rgba(248,113,113,0.55)";
      break;
    case "running":
    case "claimed":
      fill = "rgba(99,102,241,0.12)";
      border = "rgba(129,140,248,0.55)";
      break;
    case "cancelled":
      fill = "rgba(30,41,59,0.45)";
      border = "rgba(71,85,105,0.75)";
      break;
    case "memoized":
      fill = "rgba(139,92,246,0.12)";
      border = "rgba(167,139,250,0.55)";
      break;
    case "skipped":
      fill = "rgba(148,163,184,0.04)";
      border = "rgba(148,163,184,0.25)";
      break;
    case "skipped-concurrent":
      fill = "rgba(71,85,105,0.22)";
      border = "rgba(100,116,139,0.6)";
      break;
    case "superseded":
      fill = "rgba(245,158,11,0.14)";
      border = "rgba(251,191,36,0.7)";
      break;
    case "approval_pending":
      fill = "rgba(250,204,21,0.14)";
      border = "rgba(250,204,21,0.8)";
      break;
  }
  if (isSelected) border = "rgba(251,191,36,0.9)";
  return { fill, border };
}

function dagStatusClass(n: RunNode, reused = false): string {
  if (reused) return "fill-teal-300";
  const k = n.outcome || n.status;
  switch (k) {
    case "success":
      return "fill-green-400";
    case "failed":
      return "fill-red-400";
    case "running":
    case "claimed":
      return "fill-indigo-400";
    case "cancelled":
      return "fill-slate-300";
    case "memoized":
      return "fill-violet-400";
    case "skipped":
      return "fill-slate-400";
    case "skipped-concurrent":
      return "fill-slate-500";
    case "superseded":
      return "fill-amber-500";
    case "approval_pending":
      return "fill-yellow-400 animate-pulse";
    default:
      return "fill-slate-600";
  }
}

// A retry's run detail names the source jobs it reuses instead of running.
function useReusedNodeIDs(run: Run | null): {
  ids: Set<string> | null;
  priorRunID: string | null;
} {
  const reused = run?.reused_jobs;
  const ids = useMemo(
    () => (run ? new Set(reused ?? []) : null),
    [run, reused],
  );
  return { ids, priorRunID: run?.retry_of ?? null };
}

function rerunMode(run: Run): "full" | "failed" | null {
  if (!run.retry_of || !run.retry_mode) return null;
  return run.retry_mode === "all" ? "full" : "failed";
}

const EMPTY_NOTICES: Notice[] = [];

// RunNotices shows the controller's notices for this run, such as an engine
// version whose support is ending, and says when the steps could not be read.
function RunNotices({
  notices,
  stepsUnavailable,
}: {
  notices: Notice[];
  stepsUnavailable: boolean;
}) {
  if (notices.length === 0 && !stepsUnavailable) return null;
  return (
    <div className="px-4 pb-2 space-y-1" data-testid="run-notices">
      {notices.map((notice, i) => (
        <div
          key={`${notice.kind}:${i}`}
          role="status"
          className="rounded border border-amber-500/40 bg-amber-500/10 px-2 py-1 text-xs text-amber-200"
        >
          <span>{notice.reason}</span>
          {notice.hint ? <span className="ml-1 text-amber-200/80">{notice.hint}</span> : null}
          {notice.support_until ? (
            <span className="ml-1 text-amber-200/80">
              Supported until {fmtDateTime(notice.support_until)}.
            </span>
          ) : null}
        </div>
      ))}
      {stepsUnavailable ? (
        <div
          role="status"
          className="rounded border border-slate-500/40 bg-slate-500/10 px-2 py-1 text-xs text-slate-300"
        >
          Steps unavailable: this run&apos;s steps could not be read, so jobs show without them.
        </div>
      ) : null}
    </div>
  );
}

function ReuseSummary({
  run,
  nodes,
  reusedIDs,
  priorRunID,
}: {
  run: Run;
  nodes: RunNode[];
  reusedIDs: Set<string> | null;
  priorRunID: string | null;
}) {
  if (!run.retry_of) return null;
  if (reusedIDs === null) return null;
  const total = nodes.length;
  const count = reusedIDs.size;
  const mode = rerunMode(run);
  if (count === 0) {
    return (
      <div className="text-[10px] text-[var(--muted)] py-1">
        ↻ Rerun of #{priorRunID}
        {mode === "full"
          ? " -- full rerun (re-executing every node)."
          : " -- no passed nodes were reused (re-executing everything)."}
      </div>
    );
  }
  const reusedList = [...reusedIDs];
  return (
    <Tooltip
      content={
        <div className="font-mono text-[10px] max-w-md">
          <div className="text-[var(--muted)] mb-1">
            Reused from #{priorRunID}:
          </div>
          <ul className="space-y-0.5">
            {reusedList.map((id) => (
              <li key={id}>• {id}</li>
            ))}
          </ul>
        </div>
      }
    >
      <div className="text-[11px] py-1 inline-flex items-center gap-1.5 text-emerald-300">
        <span className="font-semibold">↻ Rerun from failed</span>
        <span className="text-[var(--muted)]">·</span>
        <span>
          reused {count} of {total} nodes from{" "}
          <span className="font-mono">#{priorRunID}</span>
        </span>
      </div>
    </Tooltip>
  );
}

function RerunModeChip({ run }: { run: Run }) {
  const mode = rerunMode(run);
  if (!mode) return null;
  const isFull = mode === "full";
  return (
    <Tooltip
      content={
        isFull
          ? "Rerun all: every node re-executes from scratch, even ones that passed in the source attempt."
          : "Rerun from failed: passed nodes are reused from the source attempt; only failed or unreached nodes re-execute."
      }
    >
      <span
        className={`text-[10px] px-1.5 py-0.5 rounded border font-mono shrink-0 ${
          isFull
            ? "border-amber-500/40 bg-amber-500/10 text-amber-300"
            : "border-emerald-500/40 bg-emerald-500/10 text-emerald-300"
        }`}
      >
        ↻ rerun · {isFull ? "all" : "from failed"}
      </span>
    </Tooltip>
  );
}


function CancelButton({
  runId,
  onDone,
}: {
  runId: string;
  onDone: () => void;
}) {
  const [loading, setLoading] = useState(false);
  const [armed, setArmed] = useState(false);
  useEffect(() => {
    if (!armed) return;
    const t = window.setTimeout(() => setArmed(false), 4000);
    return () => window.clearTimeout(t);
  }, [armed]);

  if (loading) {
    return (
      <button
        disabled
        className="bg-red-500/20 text-red-400 border border-red-500/30 px-2 py-1 rounded text-xs font-medium opacity-60"
      >
        ...
      </button>
    );
  }

  if (!armed) {
    return (
      <button
        onClick={(e) => {
          e.stopPropagation();
          setArmed(true);
        }}
        className="bg-red-500/20 text-red-400 border border-red-500/30 px-2 py-1 rounded text-xs font-medium hover:bg-red-500/30 transition-colors"
        title={`Cancel run ${runId}`}
      >
        Cancel
      </button>
    );
  }

  return (
    <span className="inline-flex items-center gap-1">
      <button
        onClick={async (e) => {
          e.stopPropagation();
          setLoading(true);
          setArmed(false);
          try {
            await cancelRun(runId);
            toast(`Cancel requested for ${runId}`, "info");
          } catch {
            toast(`Cancel failed for ${runId}`, "error");
          }
          onDone();
          setLoading(false);
        }}
        className="bg-red-500 text-white border border-red-400 px-2 py-1 rounded text-xs font-semibold hover:bg-red-400 transition-colors"
        title="Confirm cancel"
      >
        Confirm cancel
      </button>
      <button
        onClick={(e) => {
          e.stopPropagation();
          setArmed(false);
        }}
        className="text-[var(--muted)] hover:text-[var(--foreground)] px-1.5 py-1 rounded text-xs transition-colors"
        title="Back"
        aria-label="back"
      >
        ✕
      </button>
    </span>
  );
}

function RetryButton({ runId, onDone, runNow = false, disabled = false }: {
  runId: string;
  onDone: () => void;
  runNow?: boolean;
  disabled?: boolean;
}) {
  const [loading, setLoading] = useState(false);
  const [askingReason, setAskingReason] = useState(false);
  const [reason, setReason] = useState("");
  const submission = useRef<{ input: string; key: string } | null>(null);

  const submit = async (full: boolean, withReason = "") => {
    if (loading || disabled) return;
    setLoading(true);
    const input = JSON.stringify([runId, full, withReason]);
    if (submission.current?.input !== input) submission.current = { input, key: crypto.randomUUID() };
    let refused = "";
    const fresh = await retryRun(runId, { full, idempotencyKey: submission.current.key, reason: withReason }).catch((error: unknown) => {
      if (error instanceof TriggerRunError) refused = error.message;
      return null;
    });
    if (fresh?.run_id) {
      submission.current = null;
      setAskingReason(false);
      setReason("");
      toast(
        full
          ? `Rerun (all nodes) queued as ${fresh.run_id}`
          : `Rerun (from failed) queued as ${fresh.run_id}`,
        "success",
      );
      window.dispatchEvent(new CustomEvent("sparkwing:runs-changed"));
    } else {
      toast(refused || `Could not confirm the rerun for ${runId}. Retry the same action to check the same request safely.`, "error");
    }
    onDone();
    setLoading(false);
  };

  if (runNow) {
    return (
      <button
        disabled={loading || disabled}
        onClick={(event) => {
          event.stopPropagation();
          void submit(true);
        }}
        className="px-2 py-1 rounded text-xs font-medium border border-indigo-500/30 text-indigo-400"
      >
        {loading ? "Starting..." : "Run now"}
      </button>
    );
  }

  if (askingReason) {
    const trimmed = reason.trim();
    return (
      <span className="inline-flex items-center gap-1" onClick={(event) => event.stopPropagation()} data-testid="retry-reason-form">
        <input
          autoFocus
          value={reason}
          maxLength={1024}
          onChange={(event) => setReason(event.target.value.replace(/[\u0000-\u001f\u007f]/g, " "))}
          onKeyDown={(event) => {
            if (event.key === "Escape") setAskingReason(false);
            if (event.key === "Enter" && trimmed) void submit(false, trimmed);
          }}
          placeholder="Why should this rerun pass?"
          aria-label="Rerun reason"
          className="px-2 py-1 rounded text-xs border border-[var(--border)] bg-transparent w-56"
        />
        <button
          disabled={loading || disabled || !trimmed}
          onClick={() => void submit(false, trimmed)}
          className="px-2 py-1 rounded text-xs font-medium border border-indigo-500/30 text-indigo-400 disabled:opacity-50"
        >
          From failed
        </button>
        <button
          disabled={loading || disabled || !trimmed}
          onClick={() => void submit(true, trimmed)}
          className="px-2 py-1 rounded text-xs font-medium border border-indigo-500/30 text-indigo-400 disabled:opacity-50"
        >
          All
        </button>
        <button onClick={() => setAskingReason(false)} className="px-2 py-1 rounded text-xs text-[var(--muted)]">
          Cancel
        </button>
      </span>
    );
  }

  return (
    <ActionMenu
      align="end"
      title="Rerun"
      items={[
        {
          label: "Rerun from failed",
          description:
            "Reuse cached/passed nodes; re-execute only failed or unreached.",
          tone: "primary",
          disabled: loading || disabled,
          onSelect: () => submit(false),
        },
        {
          label: "Rerun all",
          description:
            "Re-execute every node from scratch, ignoring previous results.",
          tone: "primary",
          disabled: loading || disabled,
          onSelect: () => submit(true),
        },
        {
          label: "Rerun with a reason...",
          description: "Record why the rerun should pass, such as a known flake or the commit that fixed it.",
          disabled: loading || disabled,
          onSelect: () => setAskingReason(true),
        },
      ]}
      trigger={(open, toggle) => (
        <button
          onClick={(e) => {
            e.stopPropagation();
            toggle();
          }}
          title={disabled ? "Select one run to rerun" : `Rerun ${runId}`}
          aria-expanded={open}
          disabled={loading || disabled}
          className={`px-2 py-1 rounded text-xs font-medium border transition-colors inline-flex items-center gap-1 ${
            open
              ? "bg-indigo-500/30 text-indigo-200 border-indigo-400"
              : "bg-indigo-500/20 text-indigo-400 border-indigo-500/30 hover:bg-indigo-500/30"
          }`}
        >
          {loading ? "Starting..." : "Rerun"}
          <span aria-hidden className="text-[10px] opacity-70">
            ▾
          </span>
        </button>
      )}
    />
  );
}
