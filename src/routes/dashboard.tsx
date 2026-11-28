import { Link, createFileRoute } from "@tanstack/react-router";
import { AnimatePresence, motion } from "framer-motion";
import {
  Activity,
  ChevronRight,
  Command,
  Gauge,
  GitBranch,
  LayoutGrid,
  PanelLeft,
  RefreshCw,
  ScrollText,
  Search,
  Server,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";

import { ClusterStatusView } from "@/components/cluster-status";
import { ClusterViz } from "@/components/cluster-viz";
import { useClusterContext } from "@/components/cluster-provider";
import { FailureLab } from "@/components/failure-lab";
import { KVOperations } from "@/components/kv-operations";
import {
  CardHeader,
  ConditionBadge,
  Field,
  Metric,
  QuorumPill,
  RolePill,
  Sparkline,
  UNKNOWN,
  UnavailableNotice,
  fmtAgo,
  fmtBytes,
  fmtDuration,
  fmtMs,
  fmtNum,
} from "@/components/telemetry";
import { useRaftLog } from "@/hooks/use-cluster";
import { formatEventTime, severityColor } from "@/hooks/use-events";
import { rateOf, useSeries } from "@/hooks/use-series";
import type { NodeProbe } from "@/lib/api";
import type { LogEntryView, PeerStatus, RaftEvent } from "@/lib/raft-types";

/**
 * The console.
 *
 * Every number, chart, feed and badge below is sourced from a live node. The
 * previous version of this page animated counters to 18,420 ops/s, drew
 * sine-wave sparklines, listed five hardcoded consensus events with fixed
 * timestamps, and rendered CPU/Memory/Disk/Network meters from
 * `Math.random()`. None of that survives: where a real measurement exists it
 * is shown, and where one does not the panel says so rather than inventing it.
 */

export const Route = createFileRoute("/dashboard")({
  head: () => ({
    meta: [
      { title: "Console — Raftline" },
      {
        name: "description",
        content: "Live cluster monitoring, replication timeline, and consensus activity.",
      },
    ],
  }),
  component: Dashboard,
});

const SECTIONS = [
  { id: "overview", icon: LayoutGrid, label: "Overview" },
  { id: "replication", icon: GitBranch, label: "Replication" },
  { id: "metrics", icon: Gauge, label: "Metrics" },
  { id: "nodes", icon: Server, label: "Nodes" },
  { id: "events", icon: Activity, label: "Events" },
  { id: "logs", icon: ScrollText, label: "Log" },
] as const;

function Dashboard() {
  const [collapsed, setCollapsed] = useState(false);
  const [filter, setFilter] = useState("");

  return (
    <div className="flex min-h-screen bg-surface text-foreground">
      <Sidebar collapsed={collapsed} onToggle={() => setCollapsed((c) => !c)} />
      <div className="flex min-w-0 flex-1 flex-col">
        <TopBar filter={filter} onFilter={setFilter} />
        <main className="flex-1 space-y-6 p-6 pt-8">
          <section id="overview" className="scroll-mt-20">
            <ClusterOverview />
          </section>

          <div className="grid gap-6 lg:grid-cols-3">
            <div className="lg:col-span-2 space-y-6">
              <TopologyCard />
              <section id="replication" className="space-y-6 scroll-mt-20">
                <ReplicationTimeline />
                <ReplicationPeers />
              </section>
              <div className="card-elevated p-6">
                <div className="mb-4 flex items-center justify-between">
                  <div>
                    <h3 className="text-display text-[15px] font-semibold tracking-tight">
                      Quick Operations
                    </h3>
                    <p className="mt-1 text-[12px] text-muted-foreground">
                      Writes are committed through the leader before they return
                    </p>
                  </div>
                  <Link
                    to="/operations"
                    className="text-[12px] font-medium text-primary hover:text-primary/80 transition-colors"
                  >
                    Full Console →
                  </Link>
                </div>
                <KVOperations />
              </div>
            </div>

            <div className="space-y-6">
              <section id="metrics" className="scroll-mt-20">
                <MetricsPanel />
              </section>
              <section id="events" className="scroll-mt-20">
                <ConsensusFeed filter={filter} />
              </section>
              <ClusterStatusView />
            </div>
          </div>

          <FailureLab />

          <section id="nodes" className="grid gap-6 scroll-mt-20 lg:grid-cols-3">
            <NodeCards />
          </section>

          <section id="logs" className="scroll-mt-20">
            <LogExplorer filter={filter} />
          </section>
        </main>
      </div>
    </div>
  );
}

/* -------- Sidebar -------- */

function Sidebar({ collapsed, onToggle }: { collapsed: boolean; onToggle: () => void }) {
  const [active, setActive] = useState<string>("overview");

  // These used to be seven inert buttons. They now move the viewport to the
  // section they name; "Settings" is gone because there is nothing to configure
  // from the browser — the cluster is configured by node flags and RAFT_NODES.
  const go = (id: string) => {
    setActive(id);
    document.getElementById(id)?.scrollIntoView({ behavior: "smooth", block: "start" });
  };

  return (
    <motion.aside
      animate={{ width: collapsed ? 72 : 244 }}
      transition={{ type: "spring", stiffness: 180, damping: 22 }}
      className="sticky top-0 flex h-screen shrink-0 flex-col border-r border-border bg-sidebar"
    >
      <div className="flex h-14 items-center gap-2.5 px-4">
        <Link to="/" className="flex h-7 w-7 items-center justify-center rounded-lg bg-foreground">
          <div className="h-3 w-3 rounded-sm bg-background" />
        </Link>
        <AnimatePresence>
          {!collapsed && (
            <motion.span
              initial={{ opacity: 0, x: -6 }}
              animate={{ opacity: 1, x: 0 }}
              exit={{ opacity: 0, x: -6 }}
              className="text-display text-[13.5px] font-semibold tracking-tight"
            >
              Raftline
            </motion.span>
          )}
        </AnimatePresence>
      </div>
      <div className="mt-2 flex-1 space-y-0.5 px-2">
        {SECTIONS.map((it) => (
          <button
            key={it.id}
            onClick={() => go(it.id)}
            title={collapsed ? it.label : undefined}
            className={`group flex w-full items-center gap-3 rounded-lg px-2.5 py-2 text-[13px] font-medium transition-colors ${
              active === it.id
                ? "bg-accent text-foreground"
                : "text-muted-foreground hover:bg-accent/60 hover:text-foreground"
            }`}
          >
            <it.icon className="h-4 w-4 shrink-0" strokeWidth={1.75} />
            {!collapsed && <span className="truncate">{it.label}</span>}
          </button>
        ))}
      </div>
      <button
        onClick={onToggle}
        className="mx-3 mb-3 flex items-center justify-center rounded-lg border border-border bg-surface-elevated/60 py-2 text-muted-foreground hover:text-foreground"
      >
        <PanelLeft className="h-3.5 w-3.5" />
      </button>
    </motion.aside>
  );
}

/* -------- Top bar -------- */

function TopBar({ filter, onFilter }: { filter: string; onFilter: (v: string) => void }) {
  const { config, summary, isRefreshing, refresh } = useClusterContext();
  const inputRef = useRef<HTMLInputElement>(null);

  // The ⌘K hint used to be decoration next to a search box that filtered
  // nothing. Both now work.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        inputRef.current?.focus();
      }
      if (e.key === "Escape" && document.activeElement === inputRef.current) {
        inputRef.current?.blur();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const sourceLabel =
    config?.source === "RAFT_NODES"
      ? "RAFT_NODES"
      : config?.source === "VITE_RAFT_NODES"
        ? "VITE_RAFT_NODES (build-time)"
        : "built-in defaults";

  return (
    <div className="sticky top-0 z-20 flex h-14 items-center gap-3 border-b border-border bg-background/70 px-6 backdrop-blur-xl">
      <div className="flex items-center gap-2 text-[13px] text-muted-foreground">
        <span>Cluster</span>
        <ChevronRight className="h-3.5 w-3.5" />
        <span className="text-foreground" title={`Node list resolved from ${sourceLabel}`}>
          {summary.reachable}/{summary.configured} nodes
        </span>
        <span className="hidden rounded-full border border-border px-2 py-0.5 text-[10.5px] sm:inline">
          {sourceLabel}
        </span>
      </div>

      <div className="mx-4 flex flex-1 items-center gap-2 rounded-lg border border-border bg-surface-elevated/60 px-3 py-1.5">
        <Search className="h-3.5 w-3.5 text-muted-foreground" />
        <input
          ref={inputRef}
          value={filter}
          onChange={(e) => onFilter(e.target.value)}
          className="flex-1 bg-transparent text-[13px] outline-none placeholder:text-muted-foreground"
          placeholder="Filter events and log lines…"
        />
        <kbd className="flex items-center gap-0.5 rounded border border-border px-1.5 py-0.5 text-[10px] text-muted-foreground">
          <Command className="h-2.5 w-2.5" />K
        </kbd>
      </div>

      <ConditionBadge condition={summary.condition} />
      <button
        onClick={refresh}
        disabled={isRefreshing}
        title="Re-poll every node now"
        className="rounded-lg p-2 text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-50"
      >
        <RefreshCw className={`h-4 w-4 ${isRefreshing ? "animate-spin" : ""}`} />
      </button>
    </div>
  );
}

/* -------- Overview -------- */

function ClusterOverview() {
  const { summary, probe, leader } = useClusterContext();

  const leaderKv = leader?.status === "online" ? leader.snapshot.kv : null;
  const writeSeries = useSeries(leaderKv ? leaderKv.sets + leaderKv.deletes : null, probe?.at);
  const writesPerSec = rateOf(writeSeries);

  return (
    <motion.div
      initial={{ opacity: 0, y: 10 }}
      animate={{ opacity: 1, y: 0 }}
      transition={{ type: "spring", stiffness: 120, damping: 20 }}
      className="card-elevated relative overflow-hidden p-6"
    >
      <div className="pointer-events-none absolute inset-0 mesh-bg opacity-40" />
      <div className="relative flex flex-wrap items-end justify-between gap-6">
        <div className="min-w-0">
          <ConditionBadge condition={summary.condition} />
          <h1 className="text-display mt-2 text-3xl font-semibold tracking-tight">
            {summary.leader ? summary.leader.id : "No leader"}
            <span className="ml-3 align-middle text-[13px] font-medium text-muted-foreground">
              term {summary.term ?? UNKNOWN}
            </span>
          </h1>
          <div className="mt-1.5 max-w-xl text-[13px] text-muted-foreground">{summary.detail}</div>
          <div className="mt-2">
            <QuorumPill
              quorum={
                summary.leader?.status === "online" ? summary.leader.snapshot.raft.quorum : null
              }
            />
          </div>
        </div>

        <div className="flex flex-wrap gap-3">
          <Metric
            label="Commit index"
            value={fmtNum(summary.committedIndex)}
            hint="Highest log index the leader has committed"
          />
          <Metric
            label="Keys"
            value={fmtNum(summary.keys)}
            hint="Keys in the leader's state machine"
          />
          <Metric
            label="Write latency"
            value={fmtMs(leaderKv && leaderKv.writeSamples > 0 ? leaderKv.avgWriteLatencyMs : null)}
            hint="Mean time from request to commit+apply, measured by the leader"
          />
          <Metric
            label="Writes"
            value={writesPerSec === null ? UNKNOWN : fmtNum(writesPerSec, 2)}
            suffix=" /s"
            hint="Observed from the leader's counters across this session's polls"
          />
        </div>
      </div>

      {summary.condition === "unavailable" && (
        <div className="relative mt-5">
          <UnavailableNotice
            title="No node answered"
            detail="Start the cluster (scripts/start_cluster.sh or docker compose up) and check that RAFT_NODES points at the right addresses."
          />
        </div>
      )}
    </motion.div>
  );
}

/* -------- Topology -------- */

function TopologyCard() {
  const { summary } = useClusterContext();
  return (
    <div className="card-elevated overflow-hidden">
      <CardHeader
        title="Cluster Topology"
        subtitle="Leader at centre; links shown only where the leader reports the peer reachable"
        right={
          <span className="text-[12px] text-muted-foreground">
            {summary.leader ? `${summary.leader.id} leading` : "No leader"}
          </span>
        }
      />
      <div className="relative flex items-center justify-center bg-surface p-6">
        <ClusterViz size={440} />
      </div>
    </div>
  );
}

/* -------- Replication timeline -------- */

function replicatedCount(entry: LogEntryView, peers: PeerStatus[]): number {
  // The leader always holds the entry, so it counts toward the majority.
  return 1 + peers.filter((p) => p.matchIndex >= entry.index).length;
}

function ReplicationTimeline() {
  const { leader, summary } = useClusterContext();
  const descriptor = leader ? { id: leader.id, baseUrl: leader.baseUrl } : null;
  const { data, isLoading } = useRaftLog(descriptor, 14, !!descriptor);

  const peers = leader?.status === "online" ? leader.snapshot.raft.peers : [];
  const clusterSize = leader?.status === "online" ? leader.snapshot.raft.clusterSize : 0;

  const entries = useMemo(() => [...(data?.entries ?? [])].reverse(), [data]);

  return (
    <div className="card-elevated">
      <CardHeader
        title="Replication Timeline"
        subtitle={
          data
            ? `Entries ${data.firstIndex}–${data.lastIndex} from ${data.nodeId}${data.truncated ? " (earlier entries compacted into a snapshot)" : ""}`
            : "Last log entries as the leader holds them"
        }
        right={
          <span className="font-mono text-[11px] text-muted-foreground">
            commit {fmtNum(summary.committedIndex)}
          </span>
        }
      />

      {!descriptor && (
        <div className="p-5">
          <UnavailableNotice
            title="No leader to read the log from"
            detail="The replicated log is shown as the leader holds it. Once an election completes this fills in."
          />
        </div>
      )}

      {descriptor && isLoading && !data && (
        <div className="p-5 text-[12.5px] text-muted-foreground">Loading log…</div>
      )}

      {descriptor && data && entries.length === 0 && (
        <div className="p-5 text-[12.5px] text-muted-foreground">
          The log is empty. Write a key to see entries replicate.
        </div>
      )}

      <div className="divide-y divide-border">
        {entries.map((e, i) => {
          const status = e.applied ? "applied" : e.committed ? "committed" : "pending";
          const acks = replicatedCount(e, peers);
          const pct = clusterSize > 0 ? (acks / clusterSize) * 100 : 0;
          return (
            <motion.div
              key={`${e.term}:${e.index}`}
              initial={{ opacity: 0, x: -8 }}
              animate={{ opacity: 1, x: 0 }}
              transition={{ delay: Math.min(i, 8) * 0.02 }}
              className="flex items-center gap-4 px-6 py-2.5 hover:bg-accent/40"
            >
              <div className="w-16 font-mono text-[12px] tabular-nums text-muted-foreground">
                #{e.index}
              </div>
              <StatusDot status={status} />
              <div className="w-20 text-[12px] capitalize text-muted-foreground">{status}</div>
              <div className="min-w-0 flex-1 truncate font-mono text-[12.5px] text-foreground/85">
                {e.op ? `${e.op} ${e.key}` : e.command || "(no-op)"}
              </div>
              <div
                className="w-14 text-right font-mono text-[12px] tabular-nums text-muted-foreground"
                title="Term in which this entry was created"
              >
                t{e.term}
              </div>
              <ReplicationBar acks={acks} total={clusterSize} pct={pct} />
            </motion.div>
          );
        })}
      </div>
    </div>
  );
}

function ReplicationBar({ acks, total, pct }: { acks: number; total: number; pct: number }) {
  return (
    <div className="w-32" title={`${acks} of ${total} nodes have this entry (by matchIndex)`}>
      <div className="h-1 overflow-hidden rounded-full bg-accent">
        <motion.div
          initial={{ width: 0 }}
          animate={{ width: `${Math.min(100, pct)}%` }}
          transition={{ type: "spring", stiffness: 100, damping: 24 }}
          className="h-full rounded-full bg-primary"
        />
      </div>
      <div className="mt-1 text-right font-mono text-[10px] tabular-nums text-muted-foreground">
        {total > 0 ? `${acks}/${total}` : UNKNOWN}
      </div>
    </div>
  );
}

function StatusDot({ status }: { status: string }) {
  const color =
    status === "pending" ? "bg-warning" : status === "committed" ? "bg-primary" : "bg-success";
  return <span className={`h-1.5 w-1.5 rounded-full ${color}`} />;
}

/* -------- Per-peer replication -------- */

function ReplicationPeers() {
  const { leader, probe } = useClusterContext();

  if (!leader || leader.status !== "online") {
    return (
      <div className="card-elevated">
        <CardHeader title="Follower Replication" subtitle="Reported by the leader" />
        <div className="p-5">
          <UnavailableNotice
            title="No leader"
            detail="nextIndex, matchIndex and RPC counters are leader-side state; only the leader can report them."
          />
        </div>
      </div>
    );
  }

  const raft = leader.snapshot.raft;

  return (
    <div className="card-elevated">
      <CardHeader
        title="Follower Replication"
        subtitle={`As ${raft.nodeId} sees it · quorum ${raft.quorumSize} of ${raft.clusterSize}`}
        right={<QuorumPill quorum={raft.quorum} />}
      />
      {raft.peers.length === 0 ? (
        <div className="p-5 text-[12.5px] text-muted-foreground">
          This node has no peers configured — it is a single-node cluster.
        </div>
      ) : (
        <div className="divide-y divide-border">
          {raft.peers.map((p) => {
            const resolved = probe?.nodes.find(
              (n) => n.status === "online" && n.snapshot.raft.raftAddr === p.address,
            );
            return (
              <div key={p.address} className="px-6 py-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span
                      className={`h-1.5 w-1.5 rounded-full ${
                        p.blocked
                          ? "bg-warning"
                          : p.reachable
                            ? "bg-success breathe"
                            : "bg-destructive"
                      }`}
                    />
                    <span className="font-mono text-[12.5px] text-foreground/85">
                      {resolved?.id ?? p.address}
                    </span>
                    <span className="text-[11px] text-muted-foreground">{p.address}</span>
                    {p.blocked && (
                      <span className="rounded-full border border-warning/40 bg-warning/10 px-2 py-0.5 text-[10px] uppercase tracking-wider text-warning">
                        Blocked
                      </span>
                    )}
                    {!p.everContacted && (
                      <span className="text-[10.5px] text-muted-foreground">never contacted</span>
                    )}
                  </div>
                  <div className="font-mono text-[11px] tabular-nums text-muted-foreground">
                    lag {fmtNum(p.lag)} · rtt {p.lastRttMs > 0 ? fmtMs(p.lastRttMs) : UNKNOWN} ·{" "}
                    {fmtAgo(p.lastContactMsAgo)}
                  </div>
                </div>
                <div className="mt-2 grid grid-cols-2 gap-2 sm:grid-cols-4">
                  <Field label="nextIndex" value={fmtNum(p.nextIndex)} />
                  <Field label="matchIndex" value={fmtNum(p.matchIndex)} />
                  <Field
                    label="AppendEntries"
                    value={`${fmtNum(p.appendEntriesSent)} / ${fmtNum(p.appendEntriesFailed)} failed`}
                  />
                  <Field
                    label="Votes"
                    value={`${fmtNum(p.votesGranted)} of ${fmtNum(p.votesRequested)}`}
                    title="Votes granted by this peer, out of RequestVote RPCs sent to it"
                  />
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}

/* -------- Metrics panel -------- */

function MetricsPanel() {
  const { leader, probe } = useClusterContext();
  const raft = leader?.status === "online" ? leader.snapshot.raft : null;
  const kv = leader?.status === "online" ? leader.snapshot.kv : null;

  const at = probe?.at;

  const writeTotals = kv ? kv.sets + kv.deletes : null;
  const writeSeries = useSeries(writeTotals, at);
  const writeRate = rateOf(writeSeries);
  // Charted as its own series so the line is over real observed rates.
  const rateSeries = useSeries(writeRate, writeRate === null ? null : at);

  const latencySeries = useSeries(kv && kv.writeSamples > 0 ? kv.avgWriteLatencyMs : null, at);

  const maxLag = raft?.peers.length ? Math.max(...raft.peers.map((p) => p.lag)) : raft ? 0 : null;
  const lagSeries = useSeries(maxLag, at);

  return (
    <div className="card-elevated">
      <CardHeader
        title="Performance"
        subtitle={
          leader
            ? `Observed from ${leader.id} since this page opened`
            : "Waiting for a leader to measure"
        }
      />
      <div className="space-y-5 px-6 pb-6">
        {!leader && (
          <div className="pt-4">
            <UnavailableNotice
              title="Nothing to chart yet"
              detail="These series are recorded from the leader's own counters as the dashboard polls it."
            />
          </div>
        )}
        {leader && (
          <>
            <Sparkline
              label="Write throughput"
              unit="ops/s"
              color="var(--primary)"
              samples={rateSeries}
              decimals={2}
            />
            <Sparkline
              label="Commit latency (mean)"
              unit="ms"
              color="var(--chart-2)"
              samples={latencySeries}
              decimals={1}
            />
            <Sparkline
              label="Max follower lag"
              unit="entries"
              color="var(--chart-4)"
              samples={lagSeries}
              decimals={0}
            />
            <div className="grid grid-cols-2 gap-2 pt-1">
              <Field
                label="Reads"
                value={kv ? `${fmtNum(kv.getHits)} hit / ${fmtNum(kv.getMisses)} miss` : UNKNOWN}
              />
              <Field
                label="Read latency"
                value={fmtMs(kv && kv.readSamples > 0 ? kv.avgReadLatencyMs : null)}
              />
              <Field label="Elections won" value={fmtNum(raft?.electionsWon)} />
              <Field label="Leader changes" value={fmtNum(raft?.leaderChanges)} />
            </div>
            <p className="text-[10.5px] leading-relaxed text-muted-foreground">
              Full Prometheus series (per-peer RPC counts, election duration histograms, snapshot
              sizes) are exposed at <code className="font-mono">/metrics</code> on each node.
            </p>
          </>
        )}
      </div>
    </div>
  );
}

/* -------- Consensus feed -------- */

function matches(e: RaftEvent, filter: string): boolean {
  if (!filter.trim()) return true;
  const q = filter.toLowerCase();
  return (
    e.message.toLowerCase().includes(q) ||
    e.type.includes(q) ||
    e.nodeId.toLowerCase().includes(q) ||
    e.severity.includes(q)
  );
}

function ConsensusFeed({ filter }: { filter: string }) {
  const { events, eventsLive, streams, clearEvents } = useClusterContext();

  const shown = useMemo(
    () => events.filter((e) => matches(e, filter)).slice(0, 25),
    [events, filter],
  );

  const openCount = Object.values(streams).filter((s) => s === "open").length;

  return (
    <div className="card-elevated">
      <CardHeader
        title="Consensus Activity"
        subtitle={
          eventsLive
            ? `Streaming from ${openCount} node${openCount === 1 ? "" : "s"}`
            : "Not connected to any event stream"
        }
        right={
          <div className="flex items-center gap-2">
            <LiveBadge live={eventsLive} />
            <button
              onClick={clearEvents}
              className="rounded-md px-2 py-1 text-[11px] text-muted-foreground hover:bg-accent hover:text-foreground"
            >
              Clear
            </button>
          </div>
        }
      />
      <div className="max-h-[420px] space-y-1 overflow-y-auto px-3 pb-4">
        {shown.length === 0 && (
          <div className="px-3 py-3 text-[12px] text-muted-foreground">
            {events.length === 0
              ? "No events received yet. Elections, replication and writes appear here as they happen."
              : "No events match the current filter."}
          </div>
        )}
        {shown.map((e) => (
          <motion.div
            key={`${e.nodeId}:${e.seq}`}
            initial={{ opacity: 0, y: 4 }}
            animate={{ opacity: 1, y: 0 }}
            className="flex items-start gap-3 rounded-lg px-3 py-2 hover:bg-accent/50"
          >
            <div
              className="mt-1.5 h-1.5 w-1.5 shrink-0 rounded-full"
              style={{ background: severityColor(e.severity) }}
            />
            <div className="min-w-0 flex-1">
              <div className="text-[13px] font-medium text-foreground">{e.message}</div>
              <div className="text-[11.5px] text-muted-foreground">
                {e.nodeId} · {e.type.replace(/_/g, " ")} · term {e.term}
              </div>
            </div>
            <div className="font-mono text-[11px] tabular-nums text-muted-foreground">
              {formatEventTime(e.timestamp)}
            </div>
          </motion.div>
        ))}
      </div>
    </div>
  );
}

function LiveBadge({ live }: { live: boolean }) {
  return (
    <span className="flex items-center gap-1.5 rounded-full border border-border px-2.5 py-1 text-[11px] text-muted-foreground">
      <span
        className={`h-1.5 w-1.5 rounded-full ${live ? "bg-success breathe" : "bg-muted-foreground"}`}
      />
      {live ? "Live" : "Offline"}
    </span>
  );
}

/* -------- Node cards -------- */

function NodeCards() {
  const { probe, isLoading } = useClusterContext();

  if (isLoading && !probe) {
    return (
      <>
        {[0, 1, 2].map((i) => (
          <div key={i} className="card-elevated h-56 animate-pulse p-5" />
        ))}
      </>
    );
  }

  const nodes = [...(probe?.nodes ?? [])].sort((a, b) => a.id.localeCompare(b.id));
  if (!nodes.length) return null;

  return (
    <>
      {nodes.map((n, i) => (
        <NodeCard key={n.id} node={n} index={i} />
      ))}
    </>
  );
}

function NodeCard({ node, index }: { node: NodeProbe; index: number }) {
  const online = node.status === "online";
  const raft = online ? node.snapshot.raft : null;
  const rt = online ? node.snapshot.runtime : null;
  const storage = online ? node.snapshot.storage : null;
  const health = online ? node.snapshot.health : null;

  return (
    <motion.div
      initial={{ opacity: 0, y: 12 }}
      whileInView={{ opacity: 1, y: 0 }}
      viewport={{ once: true }}
      transition={{ delay: index * 0.06, type: "spring", stiffness: 140, damping: 20 }}
      whileHover={{ y: -2 }}
      className="card-elevated p-5"
    >
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <span
              className={`h-1.5 w-1.5 rounded-full ${
                !online
                  ? "bg-destructive"
                  : health?.status === "healthy"
                    ? "bg-success breathe"
                    : health?.status === "degraded"
                      ? "bg-warning"
                      : "bg-destructive"
              }`}
            />
            <span className="text-[11px] font-medium uppercase tracking-wider text-muted-foreground">
              {online ? health?.status : "unreachable"}
            </span>
          </div>
          <div className="text-display mt-1 text-[16px] font-semibold tracking-tight">
            {node.id}
          </div>
          <div className="truncate text-[11.5px] text-muted-foreground" title={node.baseUrl}>
            {node.baseUrl.replace(/^https?:\/\//, "")}
          </div>
        </div>
        <RolePill role={raft?.state ?? null} />
      </div>

      {!online ? (
        <div className="mt-4">
          <UnavailableNotice title="No response" detail={node.error.message} />
        </div>
      ) : (
        <>
          <div className="mt-3 text-[11.5px] text-muted-foreground">{health?.reason}</div>
          <div className="mt-4 grid grid-cols-2 gap-3">
            <Field label="Term" value={fmtNum(raft?.term)} />
            <Field
              label="Commit / applied"
              value={`${fmtNum(raft?.commitIndex)} / ${fmtNum(raft?.lastApplied)}`}
            />
            <Field
              label="Goroutines"
              value={fmtNum(rt?.goroutines)}
              title={`Go ${rt?.goVersion ?? ""} on ${rt?.numCpu ?? "?"} CPUs`}
            />
            <Field
              label="Heap"
              value={fmtBytes(rt?.heapAllocBytes)}
              title={`${fmtBytes(rt?.heapSysBytes)} reserved from the OS`}
            />
            <Field
              label="GC"
              value={`${fmtNum(rt?.numGc)} · ${fmtMs(rt?.gcPauseTotalMs)}`}
              title="Collections since start, and cumulative pause time"
            />
            <Field label="Uptime" value={fmtDuration(raft?.uptimeSeconds)} />
            <Field
              label="Store"
              value={fmtBytes(storage && storage.sizeBytes >= 0 ? storage.sizeBytes : null)}
              title={storage?.path}
            />
            <Field
              label="Log"
              value={`${fmtNum(raft?.lastLogIndex)} entries`}
              title={`${raft?.inMemoryLogLength ?? 0} in memory; snapshot through ${raft?.lastIncludedIndex ?? 0}`}
            />
          </div>
          {/* CPU, disk and network utilisation are deliberately absent: the Go
              standard library cannot measure them portably, and this project has
              no system-stats dependency. See docs/INTEGRATION_REPORT.md, D. */}
        </>
      )}
    </motion.div>
  );
}

/* -------- Log explorer -------- */

const LEVEL_OF: Record<string, string> = {
  info: "INFO",
  success: "OK",
  warn: "WARN",
  error: "ERROR",
};

function LogExplorer({ filter }: { filter: string }) {
  const { events, eventsLive, streams, nodes } = useClusterContext();

  const shown = useMemo(
    () => events.filter((e) => matches(e, filter)).slice(0, 200),
    [events, filter],
  );
  const openCount = Object.values(streams).filter((s) => s === "open").length;

  const color = (severity: string) =>
    severity === "warn"
      ? "text-warning"
      : severity === "error"
        ? "text-destructive"
        : severity === "success"
          ? "text-success"
          : "text-primary";

  return (
    <div className="card-elevated">
      <div className="flex items-center justify-between border-b border-border p-4">
        <div>
          <div className="text-display text-[15px] font-semibold tracking-tight">Log Explorer</div>
          <div className="text-[12px] text-muted-foreground">
            {eventsLive
              ? `Streaming from ${openCount} of ${nodes.length} nodes`
              : `Not streaming — ${nodes.length} nodes configured`}
          </div>
        </div>
        <LiveBadge live={eventsLive} />
      </div>
      <div className="max-h-80 overflow-y-auto p-2 font-mono text-[12px] leading-relaxed">
        {shown.length === 0 && (
          <div className="px-3 py-2 text-muted-foreground">
            {events.length === 0
              ? "Waiting for events from the cluster."
              : "No lines match the current filter."}
          </div>
        )}
        {shown.map((e) => (
          <motion.div
            key={`${e.nodeId}:${e.seq}`}
            initial={{ opacity: 0, x: -6 }}
            animate={{ opacity: 1, x: 0 }}
            className="flex gap-4 rounded-md px-3 py-1 hover:bg-accent/40"
          >
            <span className="w-20 shrink-0 text-muted-foreground">
              {formatEventTime(e.timestamp)}
            </span>
            <span className={`w-14 shrink-0 font-semibold ${color(e.severity)}`}>
              {LEVEL_OF[e.severity] ?? e.severity.toUpperCase()}
            </span>
            <span className="w-16 shrink-0 truncate text-muted-foreground">{e.nodeId}</span>
            <span className="min-w-0 text-foreground/85">
              {e.message}
              {e.fields && Object.keys(e.fields).length > 0 && (
                <span className="ml-2 text-muted-foreground">
                  {Object.entries(e.fields)
                    .map(([k, v]) => `${k}=${String(v)}`)
                    .join(" ")}
                </span>
              )}
            </span>
          </motion.div>
        ))}
      </div>
    </div>
  );
}
