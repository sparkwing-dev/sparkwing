"use client";

import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import { useEffect, useState } from "react";
import { type Approval, getPendingApprovals } from "@/lib/api";
import { useLogoutCSRFToken } from "@/lib/logoutCSRF";
import { ensureLocalSignIn, localSignedIn, logOutLocal } from "@/lib/localSession";
import { fmtDateTime, fmtFullDate } from "@/lib/timeFormat";
import TeamSwitcher from "@/components/TeamSwitcher";
import HelpMenu from "@/components/HelpMenu";
import { useTeamState } from "@/lib/useTeam";
import { navTabs } from "@/lib/navTabs";
import { startPoll } from "@/lib/poll";

const APPROVALS_POLL_MS = 10_000;

export default function Nav() {
  const pathname = usePathname();
  const router = useRouter();
  const prefetchHome = () => router.prefetch("/");
  const [pending, setPending] = useState<Approval[]>([]);
  const [approvalsError, setApprovalsError] = useState("");
  const [open, setOpen] = useState(false);
  const team = useTeamState();
  const visibleTabs = navTabs(team.status);

  useEffect(() => {
    if (!["ready", "single-team", "operator"].includes(team.status)) return;
    let cancelled = false;
    async function tick() {
      try {
        const rows = await getPendingApprovals();
        if (cancelled) return;
        setPending(rows);
        setApprovalsError("");
      } catch (err) {
        if (!cancelled) setApprovalsError(err instanceof Error ? err.message : String(err));
      }
    }
    const stop = startPoll(tick, APPROVALS_POLL_MS);
    return () => {
      cancelled = true;
      stop();
    };
  }, [team.status]);

  return (
    <header className="flex flex-wrap sm:flex-nowrap items-center gap-1 px-4 border-b border-[var(--border)] bg-[var(--surface)]">
      <Link
        href="/"
        prefetch={false}
        onMouseEnter={prefetchHome}
        onFocus={prefetchHome}
        onTouchStart={prefetchHome}
        className="text-lg font-bold py-2"
      >
        sparkwing
      </Link>
      <VersionPill />
      <TeamSwitcher />
      <nav aria-label="Primary" className="order-last sm:order-none flex items-center gap-1 w-full sm:w-auto sm:flex-1 min-w-0 overflow-x-auto ml-0 sm:ml-4 whitespace-nowrap">
        {visibleTabs.map((tab) => {
          const active = tab.external
            ? false
            : tab.href === "/"
              ? pathname === "/"
              : pathname.startsWith(tab.href);
          const className = `shrink-0 px-3 py-2 text-sm border-b-2 transition-colors ${
            active
              ? "border-[var(--accent)] text-[var(--foreground)]"
              : "border-transparent text-[var(--muted)] hover:text-[var(--foreground)]"
          }`;
          if (tab.external) {
            return (
              <a
                key={tab.href}
                href={tab.href}
                target="_blank"
                rel="noopener noreferrer"
                className={`${className} inline-flex items-center gap-1`}
              >
                {tab.label}
                <svg
                  aria-hidden="true"
                  viewBox="0 0 12 12"
                  className="w-3 h-3 opacity-70"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="1.5"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                >
                  <path d="M5 3H3v6h6V7" />
                  <path d="M7 2h3v3" />
                  <path d="M10 2 6 6" />
                </svg>
              </a>
            );
          }
          const onIntent = () => router.prefetch(tab.href);
          return (
            <Link
              key={tab.href}
              href={tab.href}
              prefetch={false}
              onMouseEnter={onIntent}
              onFocus={onIntent}
              onTouchStart={onIntent}
              className={className}
            >
              {tab.label}
            </Link>
          );
        })}
      </nav>
      {approvalsError && (
        <span role="alert" title={approvalsError} className="shrink-0 px-2 py-1 text-xs text-[var(--warning)]">
          approvals unavailable
        </span>
      )}
      <ApprovalsBadge
        pending={pending}
        open={open}
        onToggle={() => setOpen((v) => !v)}
        onClose={() => setOpen(false)}
      />
      {(team.status === "ready" || team.status === "waitlisted" || team.status === "no-team") && team.me.operator_console ? (
        <Link href="/operator" className="px-3 py-2 text-sm">
          Operator
        </Link>
      ) : null}
      <HelpMenu />
      <LogoutControl />
      <LocalLogoutControl />
    </header>
  );
}

function LogoutControl() {
  const csrfToken = useLogoutCSRFToken();
  if (!csrfToken) return null;
  return (
    <form method="POST" action="/logout">
      <input type="hidden" name="csrf_token" value={csrfToken} />
      <button
        type="submit"
        className="ml-2 px-2 py-1 text-xs rounded-sm border border-[var(--border)] text-[var(--muted)] hover:text-[var(--foreground)] hover:bg-[var(--surface-raised)]"
      >
        Log out
      </button>
    </form>
  );
}

function LocalLogoutControl() {
  const [held, setHeld] = useState(false);
  const [failure, setFailure] = useState("");
  useEffect(() => {
    void (ensureLocalSignIn() ?? Promise.resolve()).then(() => setHeld(localSignedIn()));
  }, []);
  if (!held) return null;
  return (
    <>
      <button
        type="button"
        onClick={() => {
          setFailure("");
          logOutLocal()
            .then(() => window.location.reload())
            .catch((err: unknown) => setFailure(err instanceof Error ? err.message : "sign-out failed"));
        }}
        className="ml-2 px-2 py-1 text-xs rounded-sm border border-[var(--border)] text-[var(--muted)] hover:text-[var(--foreground)] hover:bg-[var(--surface-raised)]"
      >
        Log out
      </button>
      {failure && (
        <span role="alert" className="ml-2 text-xs text-[var(--danger)]">
          {failure}
        </span>
      )}
    </>
  );
}

function VersionPill() {
  const [version, setVersion] = useState<string>("");
  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      const v = (window as unknown as { __SPARKWING_VERSION__?: string })
        .__SPARKWING_VERSION__;
      if (!cancelled && v) {
        setVersion(v);
      }
    });
    return () => {
      cancelled = true;
    };
  }, []);
  if (!version) return null;
  return (
    <span
      className="ml-2 px-1.5 py-0.5 text-[10px] font-mono rounded-sm border border-[var(--border)] text-[var(--muted)]"
      title="sparkwing CLI version"
    >
      {version}
    </span>
  );
}

function ApprovalsBadge({
  pending,
  open,
  onToggle,
  onClose,
}: {
  pending: Approval[];
  open: boolean;
  onToggle: () => void;
  onClose: () => void;
}) {
  if (pending.length === 0 && !open) {
    return null;
  }
  return (
    <div className="relative">
      <button
        type="button"
        onClick={onToggle}
        className="px-2 py-1 text-xs rounded-sm bg-indigo-500/20 text-indigo-300 hover:bg-indigo-500/30"
        title="Pending approvals"
      >
        approvals · {pending.length}
      </button>
      {open ? (
        <div
          className="absolute right-0 mt-1 w-80 bg-[var(--surface)] border border-[var(--border)] rounded-sm shadow-lg z-50"
          onMouseLeave={onClose}
        >
          {pending.length === 0 ? (
            <div className="p-3 text-sm text-[var(--muted)]">
              No pending approvals.
            </div>
          ) : (
            <ul>
              {pending.map((a) => (
                <li
                  key={`${a.run_id}/${a.job_id}`}
                  className="border-b border-[var(--border)] last:border-0"
                >
                  <Link
                    href={`/runs?run=${encodeURIComponent(a.run_id)}&node=${encodeURIComponent(a.job_id)}`}
                    className="block p-2 text-sm hover:bg-[var(--surface-raised)]"
                    onClick={onClose}
                  >
                    <div className="font-medium">{a.job_id}</div>
                    <div className="text-xs text-[var(--muted)]">
                      {a.run_id}
                    </div>
                    <div
                      className="text-xs text-[var(--muted)]"
                      title={fmtFullDate(a.requested_at)}
                    >
                      requested {fmtDateTime(a.requested_at)}
                    </div>
                    {a.message ? (
                      <div className="text-xs mt-1 truncate">{a.message}</div>
                    ) : null}
                  </Link>
                </li>
              ))}
            </ul>
          )}
        </div>
      ) : null}
    </div>
  );
}
