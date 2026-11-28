import { createFileRoute } from "@tanstack/react-router";
import { motion } from "framer-motion";
import { Link } from "@tanstack/react-router";
import { ArrowLeft, Database } from "lucide-react";
import { useState } from "react";

import { KVOperations } from "@/components/kv-operations";
import { ClusterStatusView } from "@/components/cluster-status";
import { useClusterContext } from "@/components/cluster-provider";
import {
  CardHeader,
  UNKNOWN,
  UnavailableNotice,
  fmtAgo,
  fmtMs,
  fmtNum,
} from "@/components/telemetry";
import { useKvEntries } from "@/hooks/use-cluster";
import { formatEventTime } from "@/hooks/use-events";
import type { NodeDescriptor } from "@/lib/cluster-config";

export const Route = createFileRoute("/operations")({
  head: () => ({
    meta: [
      { title: "Operations — Raft Cluster" },
      { name: "description", content: "Key-value operations and cluster status monitoring" },
    ],
  }),
  component: Operations,
});

const PAGE = 50;

function Operations() {
  return (
    <div className="min-h-screen bg-background">
      {/* Header */}
      <motion.div
        initial={{ opacity: 0, y: -10 }}
        animate={{ opacity: 1, y: 0 }}
        className="sticky top-0 z-50 border-b border-border bg-background/70 backdrop-blur-xl"
      >
        <div className="max-w-7xl mx-auto px-6 py-4 flex items-center justify-between">
          <div className="flex items-center gap-3">
            <Link
              to="/dashboard"
              className="p-2 hover:bg-accent rounded-lg transition-colors"
              title="Back to dashboard"
            >
              <ArrowLeft className="h-4 w-4" />
            </Link>
            <div className="flex items-center gap-2">
              <Database className="h-5 w-5 text-primary" />
              <div>
                <h1 className="text-lg font-semibold text-foreground">Operations</h1>
                <p className="text-xs text-muted-foreground">Key-value store interactions</p>
              </div>
            </div>
          </div>
        </div>
      </motion.div>

      {/* Main Content */}
      <div className="max-w-7xl mx-auto px-6 py-8">
        <motion.div
          initial={{ opacity: 0, y: 20 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ delay: 0.1 }}
          className="mb-8"
        >
          <h2 className="text-[13px] font-semibold uppercase tracking-wider text-muted-foreground mb-4">
            Cluster
          </h2>
          <ClusterStatusView />
        </motion.div>

        <motion.div
          initial={{ opacity: 0, y: 20 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ delay: 0.2 }}
        >
          <h2 className="text-[13px] font-semibold uppercase tracking-wider text-muted-foreground mb-4">
            Key-Value Operations
          </h2>
          <KVOperations />
        </motion.div>

        <motion.div
          initial={{ opacity: 0, y: 20 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ delay: 0.3 }}
          className="mt-8 grid gap-6 lg:grid-cols-2"
        >
          <KeyBrowser />
          <RecentOperations />
        </motion.div>

        <motion.div
          initial={{ opacity: 0, y: 20 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ delay: 0.4 }}
          className="mt-8 card-elevated p-6 bg-surface-elevated/50"
        >
          <h3 className="text-[14px] font-semibold text-foreground mb-3">About This Interface</h3>
          <ul className="space-y-2 text-[13px] text-muted-foreground">
            <li className="flex items-start gap-2">
              <span className="text-primary mt-1">•</span>
              <span>
                <strong>Set / Delete:</strong> the request is routed to the leader, appended to the
                Raft log, replicated to a majority, and only then does it return. A success here
                means the entry is committed and applied, not merely accepted.
              </span>
            </li>
            <li className="flex items-start gap-2">
              <span className="text-primary mt-1">•</span>
              <span>
                <strong>Get:</strong> served from one node's local state machine. Only the leader's
                answer is guaranteed current; a follower read is labelled as possibly stale rather
                than presented as authoritative.
              </span>
            </li>
            <li className="flex items-start gap-2">
              <span className="text-primary mt-1">•</span>
              <span>
                <strong>Cluster Status:</strong> polled every two seconds and refreshed immediately
                whenever a node pushes a state-changing event over SSE.
              </span>
            </li>
          </ul>
          <ConfiguredNodes />
        </motion.div>
      </div>
    </div>
  );
}

/** Replaces the hardcoded "localhost:8001 (Leader), 8002, 8003 (Followers)"
 *  line, which asserted both the addresses and the roles regardless of what was
 *  running. */
function ConfiguredNodes() {
  const { config, probe, nodes } = useClusterContext();

  const sourceLabel =
    config?.source === "RAFT_NODES"
      ? "the RAFT_NODES environment variable"
      : config?.source === "VITE_RAFT_NODES"
        ? "the build-time VITE_RAFT_NODES variable"
        : "the built-in localhost defaults";

  return (
    <div className="mt-4 border-t border-border pt-4">
      <div className="text-[12px] font-medium text-foreground">
        Configured nodes <span className="text-muted-foreground">— from {sourceLabel}</span>
      </div>
      <div className="mt-2 space-y-1">
        {nodes.length === 0 && (
          <div className="text-[12px] text-muted-foreground">No nodes configured.</div>
        )}
        {nodes.map((n) => {
          const p = probe?.nodes.find((x) => x.id === n.id);
          return (
            <div key={n.id} className="flex items-center gap-2 font-mono text-[12px]">
              <span className="text-foreground/85">{n.id}</span>
              <span className="text-muted-foreground">{n.baseUrl}</span>
              <span
                className={
                  p?.status === "online"
                    ? "text-success"
                    : p
                      ? "text-destructive"
                      : "text-muted-foreground"
                }
              >
                {p?.status === "online" ? p.snapshot.raft.state : p ? "unreachable" : UNKNOWN}
              </span>
            </div>
          );
        })}
      </div>
    </div>
  );
}

/** The actual contents of a node's state machine, paged from /api/kv/entries. */
function KeyBrowser() {
  const { probe, leader, nodes } = useClusterContext();
  const [pickedId, setPickedId] = useState("");
  const [offset, setOffset] = useState(0);

  const online = (probe?.nodes ?? []).filter((n) => n.status === "online");
  const target: NodeDescriptor | null = (() => {
    if (pickedId) {
      const picked = nodes.find((n) => n.id === pickedId);
      if (picked) return picked;
    }
    if (leader) return { id: leader.id, baseUrl: leader.baseUrl };
    return online.length ? { id: online[0].id, baseUrl: online[0].baseUrl } : null;
  })();

  const { data, isLoading } = useKvEntries(target, PAGE, offset, !!target);
  const rows = data ? Object.entries(data.entries).sort(([a], [b]) => a.localeCompare(b)) : [];

  return (
    <div className="card-elevated">
      <CardHeader
        title="Stored Keys"
        subtitle={
          data
            ? `${data.count} of ${data.total} keys on ${data.nodeId} · applied through ${data.lastApplied}`
            : "Contents of the selected node's state machine"
        }
        right={
          <select
            value={pickedId}
            onChange={(e) => {
              setPickedId(e.target.value);
              setOffset(0);
            }}
            className="rounded-lg border border-border bg-surface px-2 py-1 text-[12px] outline-none focus:border-primary"
          >
            <option value="">{leader ? `Leader (${leader.id})` : "First responding node"}</option>
            {online.map((n) => (
              <option key={n.id} value={n.id}>
                {n.id}
              </option>
            ))}
          </select>
        }
      />

      {!target && (
        <div className="p-5">
          <UnavailableNotice
            title="No node to read from"
            detail="Every configured node is unreachable, so the key set cannot be listed."
          />
        </div>
      )}

      {target && data && !data.servedByLeader && (
        <div className="border-b border-border bg-warning/5 px-5 py-2 text-[11.5px] text-warning">
          Served by a follower — this listing may lag the leader.
        </div>
      )}

      {target && isLoading && !data && (
        <div className="p-5 text-[12.5px] text-muted-foreground">Loading keys…</div>
      )}

      {target && data && rows.length === 0 && (
        <div className="p-5 text-[12.5px] text-muted-foreground">
          This node's state machine is empty.
        </div>
      )}

      <div className="max-h-80 divide-y divide-border overflow-y-auto">
        {rows.map(([k, v]) => (
          <div key={k} className="flex gap-4 px-5 py-2 hover:bg-accent/40">
            <span
              className="w-40 shrink-0 truncate font-mono text-[12px] text-foreground/85"
              title={k}
            >
              {k}
            </span>
            <span
              className="min-w-0 flex-1 truncate font-mono text-[12px] text-muted-foreground"
              title={v}
            >
              {v}
            </span>
          </div>
        ))}
      </div>

      {data && (data.hasMore || offset > 0) && (
        <div className="flex items-center justify-between border-t border-border px-5 py-2.5 text-[12px]">
          <button
            onClick={() => setOffset((o) => Math.max(0, o - PAGE))}
            disabled={offset === 0}
            className="rounded-md px-2 py-1 text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-40"
          >
            ← Previous
          </button>
          <span className="font-mono tabular-nums text-muted-foreground">
            {offset + 1}–{offset + data.count} of {data.total}
          </span>
          <button
            onClick={() => setOffset((o) => o + PAGE)}
            disabled={!data.hasMore}
            className="rounded-md px-2 py-1 text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-40"
          >
            Next →
          </button>
        </div>
      )}
    </div>
  );
}

/** The node's own ring buffer of recent state-machine operations. */
function RecentOperations() {
  const { leader } = useClusterContext();
  const kv = leader?.status === "online" ? leader.snapshot.kv : null;
  const ops = kv?.recentOps ?? [];

  return (
    <div className="card-elevated">
      <CardHeader
        title="Recent Operations"
        subtitle={
          kv
            ? `${fmtNum(kv.gets)} gets · ${fmtNum(kv.sets)} sets · ${fmtNum(kv.deletes)} deletes on ${leader?.id}`
            : "Recorded by the leader's state machine"
        }
      />

      {!kv && (
        <div className="p-5">
          <UnavailableNotice
            title="No leader"
            detail="Operation history is kept per node; with no leader elected there is no authoritative list to show."
          />
        </div>
      )}

      {kv && ops.length === 0 && (
        <div className="p-5 text-[12.5px] text-muted-foreground">
          No operations recorded on this node yet.
        </div>
      )}

      <div className="max-h-80 divide-y divide-border overflow-y-auto">
        {[...ops].reverse().map((o, i) => (
          <div
            key={`${o.at}-${i}`}
            className="flex items-center gap-3 px-5 py-2 hover:bg-accent/40"
          >
            <span
              className={`w-12 shrink-0 font-mono text-[11px] font-semibold ${
                o.op === "SET"
                  ? "text-success"
                  : o.op === "DELETE"
                    ? "text-destructive"
                    : "text-primary"
              }`}
            >
              {o.op}
            </span>
            <span
              className="min-w-0 flex-1 truncate font-mono text-[12px] text-foreground/85"
              title={o.key}
            >
              {o.key}
              {!o.found && o.op === "GET" && (
                <span className="ml-2 text-[11px] text-muted-foreground">not found</span>
              )}
            </span>
            <span className="shrink-0 font-mono text-[11px] tabular-nums text-muted-foreground">
              {fmtMs(o.latencyMs)}
            </span>
            <span className="w-16 shrink-0 text-right font-mono text-[11px] text-muted-foreground">
              {formatEventTime(o.at)}
            </span>
          </div>
        ))}
      </div>

      {kv && (
        <div className="grid grid-cols-2 gap-px border-t border-border bg-border">
          <div className="bg-surface px-5 py-3">
            <div className="text-[11px] uppercase tracking-wider text-muted-foreground">
              Mean read
            </div>
            <div className="mt-0.5 font-mono text-[13px] tabular-nums">
              {fmtMs(kv.readSamples > 0 ? kv.avgReadLatencyMs : null)}
              <span className="ml-1.5 text-[11px] text-muted-foreground">
                over {fmtNum(kv.readSamples)}
              </span>
            </div>
          </div>
          <div className="bg-surface px-5 py-3">
            <div className="text-[11px] uppercase tracking-wider text-muted-foreground">
              Mean write
            </div>
            <div className="mt-0.5 font-mono text-[13px] tabular-nums">
              {fmtMs(kv.writeSamples > 0 ? kv.avgWriteLatencyMs : null)}
              <span className="ml-1.5 text-[11px] text-muted-foreground">
                over {fmtNum(kv.writeSamples)}
              </span>
            </div>
          </div>
        </div>
      )}

      {leader?.status === "online" && (
        <div className="border-t border-border px-5 py-2 text-[11px] text-muted-foreground">
          Leader elected {fmtAgo(leader.snapshot.raft.msSinceLeaderChange)}
        </div>
      )}
    </div>
  );
}
