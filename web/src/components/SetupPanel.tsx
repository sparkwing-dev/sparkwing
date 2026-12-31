"use client";


import { useState } from "react";
import type { Run } from "@/lib/api";
import { copyText } from "./copyText";
import { hasTimestamp, runElapsedMs, runStartedAt, runTimestamp } from "@/lib/runTime";
import { fmtDateTime, fmtFullDate } from "@/lib/timeFormat";

function fmtMs(ms: number): string {
  if (!ms) return "-";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  const m = Math.floor(ms / 60_000);
  const s = Math.round((ms - m * 60_000) / 1000);
  return `${m}m ${s}s`;
}

function CopyButton({ value, label }: { value: string; label?: string }) {
  const [copied, setCopied] = useState(false);
  const onClick = async () => {
    if (!(await copyText(value))) return;
    setCopied(true);
    setTimeout(() => setCopied(false), 1500);
  };
  return (
    <button
      type="button"
      onClick={onClick}
      className={`text-[10px] uppercase tracking-wider font-mono px-1.5 py-0.5 rounded border transition-colors ${
        copied
          ? "border-green-500/40 text-green-400"
          : "border-[var(--border)] text-[var(--muted)] hover:text-[var(--foreground)] hover:border-[var(--muted)]"
      }`}
      title={`Copy${label ? " " + label : ""}`}
    >
      {copied ? "copied" : (label ?? "copy")}
    </button>
  );
}

function RunLink({
  runID,
  cls,
  onOpenRun,
}: {
  runID: string;
  cls: string;
  onOpenRun?: (id: string) => void;
}) {
  if (onOpenRun) {
    return (
      <button
        onClick={() => onOpenRun(runID)}
        className={`font-mono hover:underline ${cls}`}
      >
        #{runID}
      </button>
    );
  }
  return (
    <a
      href={`?run=${encodeURIComponent(runID)}`}
      className={`font-mono hover:underline ${cls}`}
    >
      #{runID}
    </a>
  );
}

function LabelRow({
  label,
  children,
  fieldKey,
  findMatchedFields,
  findActiveKey,
}: {
  label: string;
  children: React.ReactNode;
  fieldKey?: string;
  findMatchedFields?: Set<string>;
  findActiveKey?: string | null;
}) {
  const isFindHit = !!fieldKey && (findMatchedFields?.has(fieldKey) ?? false);
  const isFindCurrent = !!fieldKey && findActiveKey === `setup::${fieldKey}`;
  const findCls = isFindCurrent
    ? "bg-fuchsia-400/30 ring-1 ring-fuchsia-400"
    : isFindHit
      ? "bg-fuchsia-400/10 ring-1 ring-fuchsia-400/60"
      : "";
  return (
    <div
      data-find-key={fieldKey ? `setup::${fieldKey}` : undefined}
      className={`flex items-baseline gap-3 text-xs px-1 -mx-1 rounded ${findCls}`}
    >
      <div className="w-20 shrink-0 text-[var(--muted)] font-mono">{label}</div>
      <div className="min-w-0 flex-1 text-[var(--foreground)] font-mono break-all">
        {children}
      </div>
    </div>
  );
}

export default function SetupPanel({
  run,
  collapsed,
  onToggle,
  onOpenRun,
  inline = false,
  findMatchedFields,
  findActiveKey,
}: {
  run: Run;
  collapsed: boolean;
  onToggle: () => void;
  onOpenRun?: (id: string) => void;
  inline?: boolean;
  findMatchedFields?: Set<string>;
  findActiveKey?: string | null;
}) {
  const started = runStartedAt(run);
  const timestamp = runTimestamp(run);
  const inv = run.invocation ?? {};
  const args = run.args ?? {};
  const argKeys = Object.keys(args).sort();
  const triggerEnvKeys = inv.trigger_env_keys ?? [];

  const commitUrl =
    run.github_owner && run.github_repo && run.git_sha
      ? `https://github.com/${run.github_owner}/${run.github_repo}/commit/${run.git_sha}`
      : null;
  const branchUrl =
    run.github_owner && run.github_repo && run.git_branch
      ? `https://github.com/${run.github_owner}/${run.github_repo}/tree/${run.git_branch}`
      : null;

  return (
    <div className={inline ? "" : "border-b border-[var(--border)] shrink-0"}>
      {!inline && (
        <button
          onClick={onToggle}
          className="w-full flex items-center gap-2 px-4 py-2 text-xs text-[var(--muted)] hover:text-[var(--foreground)] transition-colors"
        >
          <span className="w-4 text-center">{collapsed ? "▸" : "▾"}</span>
          <span className="font-semibold text-[var(--foreground)]">Setup</span>
        </button>
      )}
      {(inline || !collapsed) && (
        <div className="px-4 pb-3 space-y-1">
          <LabelRow
            label="run"
            fieldKey="run-id"
            findMatchedFields={findMatchedFields}
            findActiveKey={findActiveKey}
          >
            <span
              className="cursor-pointer hover:text-cyan-300"
              onClick={() => copyText(run.id)}
              title="copy run id"
            >
              {run.id}
            </span>
          </LabelRow>
          <LabelRow
            label="pipeline"
            fieldKey="pipeline"
            findMatchedFields={findMatchedFields}
            findActiveKey={findActiveKey}
          >
            <span className="text-violet-300">{run.pipeline}</span>
          </LabelRow>
          {run.trigger_source && (
            <LabelRow
              label="trigger"
              fieldKey="trigger"
              findMatchedFields={findMatchedFields}
              findActiveKey={findActiveKey}
            >
              {run.trigger_source}
            </LabelRow>
          )}
          {run.trust_class && (
            <LabelRow label="trust">{run.trust_class}</LabelRow>
          )}
          <LabelRow label="started">
            <span title={started ? fmtFullDate(started) : "Not started"}>
              {started ? fmtDateTime(started, { seconds: true }) : "Not started"}
            </span>
            {!started && timestamp && <span> · queued {fmtDateTime(timestamp, { seconds: true })}</span>}
            {hasTimestamp(run.finished_at) && started && (
              <span className="text-[var(--muted)]">
                {" "}
                · duration {fmtMs(runElapsedMs(run) ?? 0)}
              </span>
            )}
          </LabelRow>
          {hasTimestamp(run.finished_at) && (
            <LabelRow label="finished">
              <span title={fmtFullDate(run.finished_at)}>
                {fmtDateTime(run.finished_at, { seconds: true })}
              </span>
            </LabelRow>
          )}
          {run.git_sha && (
            <LabelRow
              label="commit"
              fieldKey="commit"
              findMatchedFields={findMatchedFields}
              findActiveKey={findActiveKey}
            >
              {commitUrl ? (
                <a
                  href={commitUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-cyan-400 hover:underline"
                >
                  {run.git_sha.slice(0, 7)}
                </a>
              ) : (
                <span>{run.git_sha.slice(0, 7)}</span>
              )}
            </LabelRow>
          )}
          {run.git_branch && (
            <LabelRow
              label="branch"
              fieldKey="branch"
              findMatchedFields={findMatchedFields}
              findActiveKey={findActiveKey}
            >
              {branchUrl ? (
                <a
                  href={branchUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-amber-400 hover:underline"
                >
                  ⎇ {run.git_branch}
                </a>
              ) : (
                <span className="text-amber-400">⎇ {run.git_branch}</span>
              )}
            </LabelRow>
          )}
          {inv.reproducer && (
            <div
              data-find-key="setup::reproducer"
              className={`flex items-center gap-3 text-xs pt-1 px-1 -mx-1 rounded ${
                findActiveKey === "setup::reproducer"
                  ? "bg-fuchsia-400/30 ring-1 ring-fuchsia-400"
                  : findMatchedFields?.has("reproducer")
                    ? "bg-fuchsia-400/10 ring-1 ring-fuchsia-400/60"
                    : ""
              }`}
            >
              <div className="w-20 shrink-0 text-[var(--muted)] font-mono">
                rerun
              </div>
              <div className="min-w-0 flex-1 flex items-center gap-2">
                <code className="px-2 py-1 rounded bg-[var(--surface)] border border-[var(--border)] text-cyan-300 break-all">
                  {inv.reproducer}
                </code>
                <CopyButton value={inv.reproducer} />
              </div>
            </div>
          )}

          {argKeys.length > 0 && (
            <div className="flex items-baseline gap-3 text-xs pt-2">
              <div className="w-20 shrink-0 text-[var(--muted)] font-mono">
                args
              </div>
              <div className="min-w-0 flex-1 grid grid-cols-[max-content_1fr] gap-x-3 gap-y-0.5">
                {argKeys.map((k) => {
                  const key = `setup::arg-${k}`;
                  const isHit = findMatchedFields?.has(`arg-${k}`) ?? false;
                  const isCurrent = findActiveKey === key;
                  const findCls = isCurrent
                    ? "bg-fuchsia-400/30 ring-1 ring-fuchsia-400"
                    : isHit
                      ? "bg-fuchsia-400/10 ring-1 ring-fuchsia-400/60"
                      : "";
                  return (
                    <div
                      key={k}
                      data-find-key={key}
                      className={`contents ${findCls}`}
                    >
                      <span
                        className={`text-[var(--muted)] font-mono px-0.5 rounded ${findCls}`}
                      >
                        {k}
                      </span>
                      <span
                        className={`text-[var(--foreground)] font-mono break-all px-0.5 rounded ${findCls}`}
                      >
                        {args[k]}
                      </span>
                    </div>
                  );
                })}
              </div>
            </div>
          )}

          {triggerEnvKeys.length > 0 && (
            <div className="flex items-baseline gap-3 text-xs pt-2">
              <div className="w-20 shrink-0 text-[var(--muted)] font-mono">
                env
              </div>
              <div className="min-w-0 flex-1 flex flex-wrap gap-1.5">
                {triggerEnvKeys.map((k) => {
                  const key = `setup::env-${k}`;
                  const isHit = findMatchedFields?.has(`env-${k}`) ?? false;
                  const isCurrent = findActiveKey === key;
                  return (
                    <span
                      key={k}
                      data-find-key={key}
                      className={`px-1.5 py-0.5 rounded border border-[var(--border)] text-[var(--muted)] text-[11px] font-mono ${
                        isCurrent
                          ? "bg-fuchsia-400/30 ring-1 ring-fuchsia-400"
                          : isHit
                            ? "bg-fuchsia-400/10 ring-1 ring-fuchsia-400/60"
                            : ""
                      }`}
                    >
                      {k}
                    </span>
                  );
                })}
                <span className="text-[10px] text-[var(--muted)] italic">
                  values omitted
                </span>
              </div>
            </div>
          )}

          {(run.retry_of || run.retried_as) && (
            <div className="flex items-baseline gap-3 text-xs pt-2">
              <div className="w-20 shrink-0 text-[var(--muted)] font-mono">
                retry
              </div>
              <div className="min-w-0 flex-1 space-y-0.5 font-mono">
                {run.retry_of && (
                  <div>
                    <span className="text-[var(--muted)]">of</span>{" "}
                    <RunLink
                      runID={run.retry_of}
                      cls="text-cyan-400"
                      onOpenRun={onOpenRun}
                    />
                  </div>
                )}
                {run.retried_as && (
                  <div>
                    <span className="text-[var(--muted)]">as</span>{" "}
                    <RunLink
                      runID={run.retried_as}
                      cls="text-yellow-400"
                      onOpenRun={onOpenRun}
                    />
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
