import { motion } from "framer-motion";
import type { ReactNode } from "react";

import type { ClusterCondition } from "@/hooks/use-cluster";
import type { Sample } from "@/hooks/use-series";
import type { HealthStatus, Quorum, RaftRole } from "@/lib/raft-types";

/**
 * Shared display primitives.
 *
 * The single rule they all follow: a value that is not known renders as an
 * explicit dash, never as 0. `0` is a legitimate measurement in this system
 * (zero keys, zero failed RPCs) and must stay distinguishable from "the node
 * did not tell us".
 */

export const UNKNOWN = "—";

export function fmtNum(v: number | null | undefined, decimals = 0): string {
  if (v == null || !Number.isFinite(v)) return UNKNOWN;
  return v.toLocaleString(undefined, {
    minimumFractionDigits: decimals,
    maximumFractionDigits: decimals,
  });
}

export function fmtMs(v: number | null | undefined, decimals = 1): string {
  if (v == null || !Number.isFinite(v)) return UNKNOWN;
  if (v >= 1000) return `${(v / 1000).toFixed(2)}s`;
  return `${v.toFixed(decimals)}ms`;
}

export function fmtBytes(v: number | null | undefined): string {
  if (v == null || !Number.isFinite(v) || v < 0) return UNKNOWN;
  const units = ["B", "KB", "MB", "GB"];
  let n = v;
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i += 1;
  }
  return `${n.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

export function fmtDuration(seconds: number | null | undefined): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds < 0) return UNKNOWN;
  const s = Math.floor(seconds);
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`;
  const h = Math.floor(s / 3600);
  return `${h}h ${Math.floor((s % 3600) / 60)}m`;
}

/** "3.2s ago" from a backend `msAgo` field, where -1 means "never". */
export function fmtAgo(ms: number | null | undefined): string {
  if (ms == null || ms < 0) return "never";
  if (ms < 1000) return `${ms}ms ago`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s ago`;
  return `${Math.floor(ms / 60_000)}m ago`;
}

export function CardHeader({
  title,
  subtitle,
  right,
}: {
  title: string;
  subtitle?: ReactNode;
  right?: ReactNode;
}) {
  return (
    <div className="flex items-start justify-between gap-4 border-b border-border p-5">
      <div className="min-w-0">
        <div className="text-display text-[15px] font-semibold tracking-tight">{title}</div>
        {subtitle && <div className="mt-0.5 text-[12px] text-muted-foreground">{subtitle}</div>}
      </div>
      {right}
    </div>
  );
}

const CONDITION_STYLE: Record<ClusterCondition, { dot: string; text: string; label: string }> = {
  loading: {
    dot: "bg-muted-foreground animate-pulse",
    text: "text-muted-foreground",
    label: "Loading",
  },
  connected: { dot: "bg-success breathe", text: "text-success", label: "Connected" },
  degraded: { dot: "bg-warning", text: "text-warning", label: "Degraded" },
  unavailable: { dot: "bg-destructive", text: "text-destructive", label: "Unavailable" },
  unknown: { dot: "bg-muted-foreground", text: "text-muted-foreground", label: "Unknown" },
};

export function ConditionBadge({ condition }: { condition: ClusterCondition }) {
  const s = CONDITION_STYLE[condition];
  return (
    <span className="flex items-center gap-2">
      <span className={`h-1.5 w-1.5 rounded-full ${s.dot}`} />
      <span className={`text-[12px] font-medium uppercase tracking-wider ${s.text}`}>
        {s.label}
      </span>
    </span>
  );
}

const HEALTH_STYLE: Record<HealthStatus, string> = {
  healthy: "bg-success",
  degraded: "bg-warning",
  unavailable: "bg-destructive",
};

/** Node-level dot. `null` health means the node did not answer at all. */
export function HealthDot({ health }: { health: HealthStatus | null }) {
  if (health === null) return <span className="h-1.5 w-1.5 rounded-full bg-destructive" />;
  return (
    <span
      className={`h-1.5 w-1.5 rounded-full ${HEALTH_STYLE[health]} ${health === "healthy" ? "breathe" : ""}`}
    />
  );
}

const ROLE_STYLE: Record<RaftRole, string> = {
  Leader: "border-primary/40 bg-primary/10 text-primary",
  Follower: "border-border bg-surface text-muted-foreground",
  Candidate: "border-warning/40 bg-warning/10 text-warning",
};

export function RolePill({ role }: { role: RaftRole | null }) {
  if (!role) {
    return (
      <span className="rounded-full border border-destructive/40 bg-destructive/10 px-2 py-0.5 text-[10.5px] font-medium uppercase tracking-wider text-destructive">
        Unreachable
      </span>
    );
  }
  return (
    <span
      className={`rounded-full border px-2 py-0.5 text-[10.5px] font-medium uppercase tracking-wider ${ROLE_STYLE[role]}`}
    >
      {role}
    </span>
  );
}

export function QuorumPill({ quorum }: { quorum: Quorum | null }) {
  if (quorum === "yes") {
    return <span className="text-[12px] font-medium text-success">Quorum held</span>;
  }
  if (quorum === "no") {
    return <span className="text-[12px] font-medium text-destructive">No quorum</span>;
  }
  // "unknown" is the backend's honest answer from a follower's vantage point.
  return (
    <span
      className="text-[12px] font-medium text-muted-foreground"
      title="A follower sends no RPCs and cannot observe peer reachability, so it cannot report on quorum."
    >
      Quorum unknown
    </span>
  );
}

export function Metric({
  label,
  value,
  suffix,
  hint,
}: {
  label: string;
  value: string;
  suffix?: string;
  hint?: string;
}) {
  return (
    <div
      className="min-w-[140px] rounded-2xl border border-border bg-surface-elevated/70 px-4 py-3 backdrop-blur"
      title={hint}
    >
      <div className="text-[11px] font-medium uppercase tracking-wider text-muted-foreground">
        {label}
      </div>
      <div className="text-display mt-1 text-2xl font-semibold tabular-nums tracking-tight">
        {value}
        {suffix && <span className="text-[13px] font-medium text-muted-foreground">{suffix}</span>}
      </div>
    </div>
  );
}

/** A small labelled figure used inside node cards. */
export function Field({ label, value, title }: { label: string; value: string; title?: string }) {
  return (
    <div className="rounded-xl bg-surface p-3" title={title}>
      <div className="text-[11px] text-muted-foreground">{label}</div>
      <div className="mt-1 font-mono text-[12.5px] tabular-nums text-foreground/85">{value}</div>
    </div>
  );
}

/**
 * Line chart over real observations.
 *
 * Renders an explicit "collecting" state below two samples rather than drawing
 * a zero baseline, because a flat line at zero would read as a measurement.
 */
export function Sparkline({
  label,
  unit,
  color,
  samples,
  decimals = 1,
}: {
  label: string;
  unit: string;
  color: string;
  samples: Sample[];
  decimals?: number;
}) {
  const w = 260;
  const h = 56;
  const id = label.replace(/[^a-z0-9]/gi, "-").toLowerCase();

  const current = samples.length ? samples[samples.length - 1].v : null;

  let body: ReactNode;
  if (samples.length < 2) {
    body = (
      <div className="mt-1.5 flex h-14 items-center text-[11.5px] text-muted-foreground">
        Collecting samples…
      </div>
    );
  } else {
    const values = samples.map((s) => s.v);
    const min = Math.min(...values);
    const max = Math.max(...values);
    // A constant series has no range; pin it to the middle instead of dividing
    // by zero, and the flat line then correctly means "this did not change".
    const span = max - min || 1;

    const path = samples
      .map((s, i) => {
        const x = (i / (samples.length - 1)) * w;
        const y = h - ((s.v - min) / span) * (h - 6) - 3;
        return `${i === 0 ? "M" : "L"} ${x.toFixed(2)} ${y.toFixed(2)}`;
      })
      .join(" ");

    body = (
      <svg viewBox={`0 0 ${w} ${h}`} className="mt-1.5 h-14 w-full" preserveAspectRatio="none">
        <defs>
          <linearGradient id={`spark-${id}`} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor={color} stopOpacity="0.28" />
            <stop offset="100%" stopColor={color} stopOpacity="0" />
          </linearGradient>
        </defs>
        <path d={`${path} L ${w} ${h} L 0 ${h} Z`} fill={`url(#spark-${id})`} />
        <motion.path
          d={path}
          fill="none"
          stroke={color}
          strokeWidth={1.5}
          strokeLinecap="round"
          strokeLinejoin="round"
          initial={false}
        />
      </svg>
    );
  }

  return (
    <div>
      <div className="flex items-baseline justify-between">
        <div className="text-[12px] font-medium text-muted-foreground">{label}</div>
        <div className="text-display text-[15px] font-semibold tabular-nums">
          {fmtNum(current, decimals)}
          <span className="ml-1 text-[11px] font-medium text-muted-foreground">{unit}</span>
        </div>
      </div>
      {body}
    </div>
  );
}

/** Banner shown when the whole cluster, or a required node, is unreachable. */
export function UnavailableNotice({ title, detail }: { title: string; detail: string }) {
  return (
    <div className="rounded-xl border border-destructive/30 bg-destructive/5 px-4 py-3">
      <div className="text-[13px] font-medium text-destructive">{title}</div>
      <div className="mt-0.5 text-[12px] text-muted-foreground">{detail}</div>
    </div>
  );
}
