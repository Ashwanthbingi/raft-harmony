import { motion } from "framer-motion";
import { useMemo } from "react";

import { useClusterContext } from "@/components/cluster-provider";
import type { NodeProbe } from "@/lib/api";
import type { RaftRole } from "@/lib/raft-types";

/**
 * The cluster topology, drawn from live state.
 *
 * Everything on this canvas is observed: which node leads, which peers the
 * leader can actually reach, which links chaos injection has severed, and how
 * fast the heartbeat really is. The previous version invented five nodes and
 * animated packets between them regardless of whether any backend existed.
 *
 * Positions are the one thing that is not from the backend — a Raft cluster has
 * no geometry. The leader sits at the centre and the rest are placed evenly on
 * a ring, ordered by node id so the layout is stable across renders.
 */

type VizRole = RaftRole | "down";

interface Placed {
  id: string;
  label: string;
  role: VizRole;
  x: number;
  y: number;
  /** Raft address, used to match this node against the leader's peer list. */
  raftAddr: string | null;
  probe: NodeProbe;
}

interface Props {
  size?: number;
  compact?: boolean;
}

function roleOf(p: NodeProbe): VizRole {
  if (p.status === "unreachable") return "down";
  // A paused node is up enough to answer HTTP but is not participating in
  // consensus, so drawing it as a live follower would be misleading.
  if (p.snapshot.health.status === "unavailable") return "down";
  return p.snapshot.raft.state;
}

export function ClusterViz({ size = 560, compact = false }: Props) {
  const { probe, summary, isLoading } = useClusterContext();

  const cx = size / 2;
  const cy = size / 2;
  const r = size * 0.32;

  const placed = useMemo<Placed[]>(() => {
    const all = [...(probe?.nodes ?? [])].sort((a, b) => a.id.localeCompare(b.id));
    if (!all.length) return [];

    const leaderId = summary.leader?.id ?? null;
    const ring = all.filter((n) => n.id !== leaderId);
    const centre = all.find((n) => n.id === leaderId) ?? null;

    const out: Placed[] = [];

    const describe = (p: NodeProbe, x: number, y: number): Placed => ({
      id: p.id,
      label: p.status === "online" ? p.snapshot.raft.nodeId : p.id,
      role: roleOf(p),
      x,
      y,
      raftAddr: p.status === "online" ? p.snapshot.raft.raftAddr : null,
      probe: p,
    });

    if (centre) out.push(describe(centre, cx, cy));

    // With no leader there is no centre, so every node goes on the ring — which
    // is itself an accurate picture of a cluster mid-election.
    const count = ring.length || 1;
    ring.forEach((p, i) => {
      const angle = (i / count) * Math.PI * 2 - Math.PI / 2;
      out.push(describe(p, cx + Math.cos(angle) * r, cy + Math.sin(angle) * r));
    });

    return out;
  }, [probe, summary.leader, cx, cy, r]);

  const leaderPlaced = placed.find((p) => p.id === summary.leader?.id);
  const leaderPeers =
    leaderPlaced?.probe.status === "online" ? leaderPlaced.probe.snapshot.raft.peers : [];

  /** A link is live only if the leader's own peer record says the peer is
   *  reachable and not chaos-blocked. */
  const linkState = (target: Placed): "live" | "severed" => {
    if (!leaderPlaced || target.id === leaderPlaced.id) return "severed";
    const peer = leaderPeers.find((p) => p.address === target.raftAddr);
    if (!peer) return "severed";
    if (peer.blocked || !peer.reachable) return "severed";
    return target.role === "down" ? "severed" : "live";
  };

  const heartbeatMs =
    leaderPlaced?.probe.status === "online"
      ? leaderPlaced.probe.snapshot.raft.heartbeatIntervalMs
      : 1000;

  const partitioned = leaderPeers.some((p) => p.blocked);

  if (!placed.length) {
    return (
      <div
        className="flex items-center justify-center rounded-2xl border border-dashed border-border text-[13px] text-muted-foreground"
        style={{ width: size, height: size }}
      >
        {isLoading ? "Contacting nodes…" : "No nodes configured."}
      </div>
    );
  }

  return (
    <div className="relative overflow-hidden" style={{ width: size, height: size }}>
      <svg className="absolute inset-0" width={size} height={size}>
        <defs>
          <radialGradient id="viz-glow" cx="50%" cy="50%">
            <stop offset="0%" stopColor="var(--leader)" stopOpacity="0.18" />
            <stop offset="70%" stopColor="var(--leader)" stopOpacity="0" />
          </radialGradient>
          <linearGradient id="viz-edge" x1="0" y1="0" x2="1" y2="0">
            <stop offset="0%" stopColor="var(--primary)" stopOpacity="0.15" />
            <stop offset="50%" stopColor="var(--primary)" stopOpacity="0.55" />
            <stop offset="100%" stopColor="var(--primary)" stopOpacity="0.15" />
          </linearGradient>
        </defs>

        {leaderPlaced && <circle cx={cx} cy={cy} r={r * 1.6} fill="url(#viz-glow)" />}
        {[0, 1, 2].map((i) => (
          <circle
            key={i}
            cx={cx}
            cy={cy}
            r={r * (0.6 + i * 0.3)}
            fill="none"
            stroke="var(--border)"
            strokeDasharray="2 6"
            opacity={0.5}
          />
        ))}

        {leaderPlaced &&
          placed
            .filter((n) => n.id !== leaderPlaced.id)
            .map((n) => {
              const state = linkState(n);
              const mx = (leaderPlaced.x + n.x) / 2;
              const my = (leaderPlaced.y + n.y) / 2;
              const nx = -(n.y - leaderPlaced.y);
              const ny = n.x - leaderPlaced.x;
              const len = Math.hypot(nx, ny) || 1;
              const qx = mx + (nx / len) * 30;
              const qy = my + (ny / len) * 30;
              const path = `M ${leaderPlaced.x} ${leaderPlaced.y} Q ${qx} ${qy} ${n.x} ${n.y}`;

              if (state === "severed") {
                return (
                  <path
                    key={`sev-${n.id}`}
                    d={path}
                    fill="none"
                    stroke="var(--muted-foreground)"
                    strokeWidth={1}
                    strokeDasharray="3 6"
                    opacity={0.25}
                  />
                );
              }

              return (
                <g key={`link-${n.id}`}>
                  <path d={path} fill="none" stroke="url(#viz-edge)" strokeWidth={1.5} />
                  <path
                    d={path}
                    fill="none"
                    stroke="var(--primary)"
                    strokeWidth={2}
                    className="flow-line"
                    opacity={0.7}
                  />
                  {/* One packet per real heartbeat interval. */}
                  <circle r={3.5} fill="var(--primary)">
                    <animateMotion
                      dur={`${Math.max(heartbeatMs, 250) / 1000}s`}
                      repeatCount="indefinite"
                      path={path}
                    />
                    <animate
                      attributeName="opacity"
                      values="0;1;1;0"
                      dur={`${Math.max(heartbeatMs, 250) / 1000}s`}
                      repeatCount="indefinite"
                    />
                  </circle>
                </g>
              );
            })}

        {/* The barrier appears only when chaos injection is genuinely dropping
            RPCs, not as decoration. */}
        {partitioned && (
          <motion.line
            x1={cx}
            y1={12}
            x2={cx}
            y2={size - 12}
            stroke="var(--warning)"
            strokeWidth={1.25}
            strokeDasharray="4 8"
            initial={{ opacity: 0 }}
            animate={{ opacity: 0.7 }}
            transition={{ duration: 0.4 }}
          />
        )}
      </svg>

      {placed.map((n) => {
        if (n.role !== "Leader" && n.role !== "Candidate") return null;
        const color = n.role === "Candidate" ? "var(--warning)" : "var(--leader)";
        return (
          <div
            key={`pulse-${n.id}`}
            className="absolute rounded-full pulse-ring"
            style={{
              left: n.x - 44,
              top: n.y - 44,
              width: 88,
              height: 88,
              background: `color-mix(in oklab, ${color} 25%, transparent)`,
            }}
          />
        );
      })}

      {placed.map((n, i) => (
        <motion.div
          key={n.id}
          className="absolute"
          initial={{ opacity: 0, scale: 0.6 }}
          animate={{ opacity: n.role === "down" ? 0.4 : 1, scale: 1 }}
          transition={{ type: "spring", stiffness: 180, damping: 16, delay: i * 0.04 }}
          style={{
            left: n.x - (n.role === "Leader" ? 44 : 36),
            top: n.y - (n.role === "Leader" ? 44 : 36),
          }}
        >
          <NodeBadge node={n} compact={compact} />
        </motion.div>
      ))}
    </div>
  );
}

function NodeBadge({ node, compact }: { node: Placed; compact: boolean }) {
  const isLeader = node.role === "Leader";
  const size = isLeader ? 88 : 72;

  const roleLabel =
    node.role === "down" ? (node.probe.status === "unreachable" ? "Offline" : "Paused") : node.role;

  const dot =
    node.role === "down"
      ? "var(--destructive)"
      : node.role === "Candidate"
        ? "var(--warning)"
        : "var(--success)";

  const title =
    node.probe.status === "unreachable"
      ? `${node.probe.baseUrl} — ${node.probe.error.message}`
      : `${node.probe.baseUrl} · term ${node.probe.snapshot.raft.term} · commit ${node.probe.snapshot.raft.commitIndex}`;

  return (
    <div
      title={title}
      className="glass-strong flex flex-col items-center justify-center rounded-full text-center"
      style={{
        width: size,
        height: size,
        boxShadow: isLeader ? "var(--shadow-leader)" : "var(--shadow-card)",
        filter: node.role === "down" ? "grayscale(0.6)" : undefined,
      }}
    >
      <div className="flex items-center gap-1">
        <span
          className={`inline-block h-1.5 w-1.5 rounded-full ${node.role === "down" ? "" : "breathe"}`}
          style={{ background: dot }}
        />
        <span className="text-[10px] font-medium uppercase tracking-wider text-muted-foreground">
          {roleLabel}
        </span>
      </div>
      {!compact && (
        <>
          <div className="mt-0.5 text-[11px] font-semibold text-foreground/90">{node.label}</div>
          {node.probe.status === "online" && (
            <div className="font-mono text-[9.5px] text-muted-foreground">
              t{node.probe.snapshot.raft.term}
            </div>
          )}
        </>
      )}
    </div>
  );
}
