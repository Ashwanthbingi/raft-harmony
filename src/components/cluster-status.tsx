import { motion } from "framer-motion";
import { AlertCircle, CheckCircle2, RefreshCw } from "lucide-react";
import { useEffect, useState } from "react";

import { useClusterContext } from "@/components/cluster-provider";
import {
  CardHeader,
  ConditionBadge,
  Field,
  fmtAgo,
  fmtDuration,
  fmtNum,
  RolePill,
  UNKNOWN,
} from "@/components/telemetry";
import type { NodeProbe } from "@/lib/api";

/**
 * Per-node cluster status.
 *
 * Rewritten to read from the shared cluster probe. The previous version polled
 * on its own 3s timer, defaulted every node to up via `(node as any).isUp ?? true`,
 * and printed a hardcoded "Healthy" in the summary regardless of what the
 * backend said — so a fully dead cluster rendered as three healthy nodes.
 */

function useTick(ms: number) {
  const [, setN] = useState(0);
  useEffect(() => {
    const t = setInterval(() => setN((n) => n + 1), ms);
    return () => clearInterval(t);
  }, [ms]);
}

export function ClusterStatusView() {
  const { probe, summary, isLoading, isRefreshing, refresh, nodes } = useClusterContext();

  // Only to keep the "Xs ago" label moving between polls.
  useTick(1000);

  if (isLoading && !probe) {
    return (
      <div className="card-elevated p-6 animate-pulse">
        <div className="h-6 bg-accent rounded w-32 mb-4" />
        <div className="space-y-3">
          {[1, 2, 3].map((i) => (
            <div key={i} className="h-12 bg-accent rounded" />
          ))}
        </div>
      </div>
    );
  }

  const list = [...(probe?.nodes ?? [])].sort((a, b) => a.id.localeCompare(b.id));
  const age = probe ? Math.max(0, Math.round((Date.now() - probe.at) / 1000)) : null;

  return (
    <motion.div
      initial={{ opacity: 0, y: 10 }}
      animate={{ opacity: 1, y: 0 }}
      transition={{ type: "spring", stiffness: 120, damping: 20 }}
      className="card-elevated overflow-hidden"
    >
      <CardHeader
        title="Cluster Status"
        subtitle={
          probe
            ? `${summary.reachable}/${summary.configured} nodes responding • polled ${age}s ago`
            : `${nodes.length} nodes configured • no response yet`
        }
        right={
          <button
            onClick={refresh}
            disabled={isRefreshing}
            className="p-2 rounded-lg hover:bg-accent transition-colors disabled:opacity-50"
            title="Re-poll every node now"
          >
            <RefreshCw className={`h-4 w-4 ${isRefreshing ? "animate-spin" : ""}`} />
          </button>
        }
      />

      {list.length === 0 && (
        <div className="p-6 text-[13px] text-muted-foreground">
          No nodes are configured. Set RAFT_NODES to a comma-separated list of
          <code className="mx-1 font-mono text-[12px]">id=http://host:port</code> pairs.
        </div>
      )}

      <div className="divide-y divide-border">
        {list.map((node, i) => (
          <NodeRow key={node.id} node={node} index={i} />
        ))}
      </div>

      <div className="bg-surface p-4 border-t border-border">
        <div className="grid grid-cols-3 gap-4">
          <div>
            <div className="text-[11px] text-muted-foreground font-medium uppercase tracking-wider">
              Nodes up
            </div>
            <div className="text-[18px] font-semibold mt-1 tabular-nums">
              {summary.reachable}
              <span className="text-[13px] text-muted-foreground">/{summary.configured}</span>
            </div>
          </div>
          <div>
            <div className="text-[11px] text-muted-foreground font-medium uppercase tracking-wider">
              Leader
            </div>
            <div className="text-[18px] font-semibold mt-1 truncate" title={summary.detail}>
              {summary.leader?.id ?? UNKNOWN}
            </div>
          </div>
          <div>
            <div className="text-[11px] text-muted-foreground font-medium uppercase tracking-wider">
              Condition
            </div>
            <div className="mt-2" title={summary.detail}>
              <ConditionBadge condition={summary.condition} />
            </div>
          </div>
        </div>
      </div>
    </motion.div>
  );
}

function NodeRow({ node, index }: { node: NodeProbe; index: number }) {
  const online = node.status === "online";
  const raft = online ? node.snapshot.raft : null;
  const health = online ? node.snapshot.health : null;

  const stateColor =
    !online || health?.status === "unavailable"
      ? "bg-muted-foreground"
      : raft?.state === "Leader"
        ? "bg-primary"
        : raft?.state === "Candidate"
          ? "bg-warning"
          : "bg-chart-3";

  const icon = !online
    ? "⚠️"
    : health?.status === "unavailable"
      ? "⏸️"
      : raft?.state === "Leader"
        ? "👑"
        : raft?.state === "Candidate"
          ? "⏱️"
          : "📍";

  return (
    <motion.div
      initial={{ opacity: 0, x: -8 }}
      animate={{ opacity: 1, x: 0 }}
      transition={{ delay: index * 0.05 }}
      className="p-4 hover:bg-accent/40 transition-colors"
    >
      <div className="flex items-center justify-between gap-4">
        <div className="flex items-center gap-3 min-w-0">
          <div
            className={`h-8 w-8 rounded-lg ${stateColor} flex items-center justify-center text-lg shrink-0`}
          >
            {icon}
          </div>
          <div className="min-w-0">
            <div className="text-[13px] font-medium text-foreground truncate">{node.id}</div>
            <div className="text-[11px] text-muted-foreground truncate" title={node.baseUrl}>
              {node.baseUrl.replace(/^https?:\/\//, "")}
              {raft && ` · raft ${raft.raftAddr}`}
            </div>
          </div>
        </div>

        <div className="flex items-center gap-4 flex-shrink-0">
          <div className="text-right">
            <div className="flex items-center justify-end gap-2">
              {online && health?.status === "healthy" ? (
                <CheckCircle2 className="h-3.5 w-3.5 text-success" />
              ) : (
                <AlertCircle
                  className={`h-3.5 w-3.5 ${online ? "text-warning" : "text-destructive"}`}
                />
              )}
              <span className="text-[12px] font-mono tabular-nums">
                {raft ? `Term ${raft.term}` : UNKNOWN}
              </span>
            </div>
            <div className="text-[11px] text-muted-foreground mt-1">
              {online ? health?.reason : node.error.message}
            </div>
          </div>

          <RolePill role={raft?.state ?? null} />
        </div>
      </div>

      {/* Replaces the animated bars that used to pulse on every row regardless
          of whether the node was reachable. These are the node's own numbers. */}
      <div className="mt-3 grid grid-cols-2 gap-2 sm:grid-cols-4">
        <Field label="Commit" value={fmtNum(raft?.commitIndex)} />
        <Field label="Applied" value={fmtNum(raft?.lastApplied)} />
        <Field
          label="Keys"
          value={fmtNum(online ? node.snapshot.kv.keys : null)}
          title="Keys in this node's local state machine"
        />
        <Field
          label={raft?.isLeader ? "Uptime" : "Leader contact"}
          value={
            raft
              ? raft.isLeader
                ? fmtDuration(raft.uptimeSeconds)
                : fmtAgo(raft.msSinceLeaderContact)
              : UNKNOWN
          }
        />
      </div>
    </motion.div>
  );
}
