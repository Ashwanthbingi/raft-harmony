import { AnimatePresence, motion } from "framer-motion";
import { Camera, Loader2, PlayCircle, RotateCcw, Scissors, Vote, Zap } from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";

import { ClusterViz } from "@/components/cluster-viz";
import { useClusterContext } from "@/components/cluster-provider";
import { ConditionBadge, UNKNOWN, fmtBytes, fmtMs } from "@/components/telemetry";
import { formatEventTime, severityColor } from "@/hooks/use-events";
import {
  ApiError,
  chaosHeal,
  chaosPause,
  chaosPartition,
  chaosResume,
  chaosStepDown,
  triggerSnapshot,
} from "@/lib/api";
import type { NodeProbe } from "@/lib/api";
import type { EventType } from "@/lib/raft-types";

/**
 * Failure injection against the real cluster.
 *
 * This panel used to be a scripted animation: it kept its own `term` counter,
 * faked five nodes, and played a timed sequence of captions that ran identically
 * whether or not a backend existed. Every control here now issues a real request
 * to a real node, and everything displayed afterwards comes back from the
 * cluster's own event stream and status poll.
 *
 * The chaos endpoints only exist on nodes started with `-enable-chaos`. When no
 * node reports chaos enabled the controls are disabled with that reason shown,
 * rather than offered and then refused with a 403.
 */

const SIZE = 440;

/** Event types this panel cares about. Replication and apply chatter would bury
 *  the failure narrative, so they stay in the main dashboard feed. */
const LAB_EVENTS: ReadonlySet<EventType> = new Set<EventType>([
  "state_change",
  "term_change",
  "leader_change",
  "election_started",
  "election_won",
  "peer_up",
  "peer_down",
  "snapshot_created",
  "snapshot_installed",
  "membership_change",
  "chaos",
  "replication_failed",
  "node_started",
]);

function errorToast(action: string, err: unknown) {
  if (err instanceof ApiError) {
    if (err.code === "CHAOS_DISABLED") {
      toast.error("Failure injection is disabled", {
        description: "Start the node with -enable-chaos to allow this.",
      });
      return;
    }
    toast.error(`${action} failed`, { description: err.message });
    return;
  }
  toast.error(`${action} failed`, {
    description: err instanceof Error ? err.message : String(err),
  });
}

export function FailureLab() {
  const { probe, summary, nodes, events, chaosAvailable, refresh, leader } = useClusterContext();

  const [targetId, setTargetId] = useState<string>("");
  const [busy, setBusy] = useState<string | null>(null);

  const online = (probe?.nodes ?? []).filter(
    (n): n is Extract<NodeProbe, { status: "online" }> => n.status === "online",
  );

  // Default to the leader, since that is the interesting node to disrupt.
  const effectiveTargetId = targetId || leader?.id || probe?.nodes[0]?.id || "";
  const targetProbe = probe?.nodes.find((n) => n.id === effectiveTargetId) ?? null;
  const targetDescriptor = nodes.find((n) => n.id === effectiveTargetId) ?? null;

  const targetRaft = targetProbe?.status === "online" ? targetProbe.snapshot.raft : null;
  const targetChaos = targetRaft?.chaos ?? null;
  const isPaused = targetChaos?.paused ?? false;
  const isPartitioned = (targetChaos?.blockedPeers.length ?? 0) > 0;
  const targetOnline = targetProbe?.status === "online";
  const targetChaosEnabled = targetChaos?.enabled ?? false;

  const labEvents = useMemo(
    () => events.filter((e) => LAB_EVENTS.has(e.type)).slice(0, 12),
    [events],
  );

  const run = async <Result,>(
    name: string,
    fn: () => Promise<Result>,
    done: (r: Result) => void,
  ) => {
    setBusy(name);
    try {
      const res = await fn();
      done(res);
      // The event stream usually beats this, but an explicit refresh guarantees
      // the panel reflects the new state even if the stream is down.
      refresh();
    } catch (err) {
      errorToast(name, err);
    } finally {
      setBusy(null);
    }
  };

  const doPause = () =>
    targetDescriptor &&
    run(
      "Kill node",
      () => chaosPause(targetDescriptor),
      (r) =>
        toast.warning(`${r.nodeId} stopped participating`, {
          description: "It no longer sends or answers Raft RPCs. Watch for a re-election.",
        }),
    );

  const doResume = () =>
    targetDescriptor &&
    run(
      "Restart node",
      () => chaosResume(targetDescriptor),
      (r) =>
        toast.success(`${r.nodeId} rejoined`, {
          description: `Now ${r.state} at term ${r.term}. It will catch up via AppendEntries.`,
        }),
    );

  /** Isolates the target from every other node in both directions with one
   *  call: peer Raft addresses block its outbound RPCs, peer node ids block the
   *  inbound ones. */
  const doPartition = () => {
    if (!targetDescriptor || !targetRaft) return;
    const others = online.filter((n) => n.id !== effectiveTargetId);
    const tokens = [
      ...others.map((n) => n.snapshot.raft.raftAddr),
      ...others.map((n) => n.snapshot.raft.nodeId),
    ];
    if (!tokens.length) {
      toast.error("Nothing to partition from", {
        description: "No other node is currently reachable.",
      });
      return;
    }
    return run(
      "Partition",
      () => chaosPartition(targetDescriptor, tokens),
      (r) =>
        toast.warning(`${r.nodeId} isolated`, {
          description: `Blocking ${r.chaos.blockedPeers.length} peer tokens. A minority side cannot commit.`,
        }),
    );
  };

  const doHeal = () =>
    targetDescriptor &&
    run(
      "Heal",
      () => chaosHeal(targetDescriptor, []),
      (r) =>
        toast.success(`${r.nodeId} reconnected`, {
          description: "All blocks cleared; logs will reconcile on the next AppendEntries.",
        }),
    );

  const doStepDown = () =>
    targetDescriptor &&
    run(
      "Trigger election",
      () => chaosStepDown(targetDescriptor),
      (r) =>
        toast.info(`${r.nodeId} stepped down`, {
          description: `Now ${r.state}. It will not campaign for two election windows.`,
        }),
    );

  const doSnapshot = () =>
    targetDescriptor &&
    run(
      "Snapshot",
      () => triggerSnapshot(targetDescriptor),
      (r) =>
        toast.success(`Snapshot on ${r.nodeId}`, {
          description: `Compacted through index ${r.lastIncludedIndex} (term ${r.lastIncludedTerm}) · ${fmtBytes(
            r.sizeBytes,
          )} · ${fmtMs(r.durationMs)} · ${r.entriesRemaining} entries remain`,
        }),
    );

  const chaosHint = !chaosAvailable
    ? "No node was started with -enable-chaos, so failure injection is unavailable."
    : !targetOnline
      ? "The selected node is not responding."
      : !targetChaosEnabled
        ? `${effectiveTargetId} was started without -enable-chaos.`
        : null;

  return (
    <div className="card-elevated overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-4 border-b border-border p-5">
        <div>
          <div className="text-display text-[15px] font-semibold tracking-tight">Failure Lab</div>
          <div className="mt-0.5 text-[12px] text-muted-foreground">
            Real failure injection against the running cluster
          </div>
        </div>
        <div className="flex items-center gap-3 rounded-full border border-border bg-surface px-3 py-1.5">
          <ConditionBadge condition={summary.condition} />
          <span className="font-mono text-[11px] tabular-nums text-muted-foreground">
            term {summary.term ?? UNKNOWN}
          </span>
        </div>
      </div>

      <div className="grid gap-0 md:grid-cols-[minmax(0,1fr)_340px]">
        <div className="relative flex items-center justify-center bg-surface p-6">
          <ClusterViz size={SIZE} />
          <AnimatePresence>
            {summary.condition === "degraded" && (
              <motion.div
                initial={{ opacity: 0, y: 6 }}
                animate={{ opacity: 1, y: 0 }}
                exit={{ opacity: 0 }}
                className="glass pointer-events-none absolute bottom-4 left-1/2 max-w-[90%] -translate-x-1/2 truncate rounded-full px-3 py-1.5 text-[11.5px] font-medium tracking-tight text-foreground/85"
              >
                {summary.detail}
              </motion.div>
            )}
          </AnimatePresence>
        </div>

        <div className="flex flex-col border-t border-border md:border-l md:border-t-0">
          <div className="space-y-3 p-4">
            <div>
              <label className="mb-1.5 block text-[11px] font-medium uppercase tracking-wider text-muted-foreground">
                Target node
              </label>
              <select
                value={effectiveTargetId}
                onChange={(e) => setTargetId(e.target.value)}
                className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-[13px] outline-none focus:border-primary focus:ring-1 focus:ring-primary"
              >
                {(probe?.nodes ?? []).map((n) => (
                  <option key={n.id} value={n.id}>
                    {n.id}
                    {n.status === "online"
                      ? ` — ${n.snapshot.raft.state}${n.snapshot.raft.chaos.paused ? " (stopped)" : ""}`
                      : " — unreachable"}
                  </option>
                ))}
              </select>
            </div>

            <div className="grid grid-cols-2 gap-2">
              <LabButton
                onClick={isPaused ? doResume : doPause}
                busy={busy === (isPaused ? "Restart node" : "Kill node")}
                disabled={busy !== null || !!chaosHint}
                icon={isPaused ? PlayCircle : Zap}
                label={isPaused ? "Restart node" : "Kill node"}
                hint={isPaused ? "Rejoin consensus" : "Stop answering RPCs"}
                tone={isPaused ? "primary" : undefined}
              />
              <LabButton
                onClick={isPartitioned ? doHeal : doPartition}
                busy={busy === (isPartitioned ? "Heal" : "Partition")}
                disabled={busy !== null || !!chaosHint}
                icon={isPartitioned ? PlayCircle : Scissors}
                label={isPartitioned ? "Reconnect" : "Partition"}
                hint={isPartitioned ? "Clear all blocks" : "Isolate from peers"}
                tone={isPartitioned ? "primary" : undefined}
              />
              <LabButton
                onClick={doStepDown}
                busy={busy === "Trigger election"}
                disabled={busy !== null || !!chaosHint || targetRaft?.state !== "Leader"}
                icon={Vote}
                label="Trigger election"
                hint={
                  targetRaft?.state === "Leader"
                    ? "Leader steps down"
                    : "Only the leader can step down"
                }
              />
              <LabButton
                onClick={doSnapshot}
                busy={busy === "Snapshot"}
                disabled={busy !== null || !targetOnline}
                icon={Camera}
                label="Snapshot"
                hint="Compact this node's log"
              />
              <LabButton
                onClick={() => refresh()}
                busy={false}
                disabled={busy !== null}
                icon={RotateCcw}
                label="Re-poll"
                hint="Refetch every node now"
                className="col-span-2"
              />
            </div>

            {chaosHint && (
              <div className="rounded-lg border border-border bg-surface px-3 py-2 text-[11px] text-muted-foreground">
                {chaosHint} Snapshot and Re-poll remain available.
              </div>
            )}

            <p className="text-xs text-muted-foreground">
              Fixed voter configuration. Runtime membership changes are not supported.
            </p>
          </div>

          <div className="border-t border-border px-4 py-3 text-[11px] font-medium uppercase tracking-wider text-muted-foreground">
            Event Timeline
          </div>
          <div className="flex-1 space-y-1 overflow-y-auto px-2 pb-3">
            {labEvents.length === 0 && (
              <div className="px-3 py-2 text-[11.5px] text-muted-foreground">
                No consensus events received yet.
              </div>
            )}
            <AnimatePresence initial={false}>
              {labEvents.map((e) => (
                <motion.div
                  key={`${e.nodeId}:${e.seq}`}
                  layout
                  initial={{ opacity: 0, x: -8, height: 0 }}
                  animate={{ opacity: 1, x: 0, height: "auto" }}
                  exit={{ opacity: 0, x: 8 }}
                  transition={{ type: "spring", stiffness: 220, damping: 26 }}
                  className="flex items-start gap-2.5 rounded-lg px-3 py-2 hover:bg-accent/40"
                >
                  <span
                    className="mt-1.5 h-1.5 w-1.5 shrink-0 rounded-full"
                    style={{ background: severityColor(e.severity) }}
                  />
                  <div className="min-w-0 flex-1">
                    <div className="text-[12.5px] font-medium text-foreground">{e.message}</div>
                    <div className="truncate text-[11px] text-muted-foreground">
                      {e.nodeId} · {e.type.replace(/_/g, " ")} · term {e.term}
                    </div>
                  </div>
                  <div className="font-mono text-[10.5px] tabular-nums text-muted-foreground">
                    {formatEventTime(e.timestamp)}
                  </div>
                </motion.div>
              ))}
            </AnimatePresence>
          </div>
        </div>
      </div>
    </div>
  );
}

function LabButton({
  onClick,
  disabled,
  busy,
  icon: Icon,
  label,
  hint,
  className = "",
  tone,
}: {
  onClick: () => void;
  disabled?: boolean;
  busy?: boolean;
  icon: typeof Zap;
  label: string;
  hint: string;
  className?: string;
  tone?: "primary";
}) {
  return (
    <motion.button
      whileHover={{ y: disabled ? 0 : -1 }}
      whileTap={{ scale: disabled ? 1 : 0.98 }}
      onClick={onClick}
      disabled={disabled}
      title={disabled ? hint : undefined}
      className={`group flex flex-col items-start gap-1 rounded-xl border border-border bg-surface-elevated/70 p-3 text-left transition-colors ${
        disabled
          ? "cursor-not-allowed opacity-50"
          : "hover:border-foreground/20 hover:bg-surface-elevated"
      } ${tone === "primary" ? "border-primary/40" : ""} ${className}`}
    >
      <div className="flex items-center gap-1.5 text-[12.5px] font-medium text-foreground">
        {busy ? (
          <Loader2 className="h-3.5 w-3.5 animate-spin" />
        ) : (
          <Icon className="h-3.5 w-3.5" strokeWidth={1.75} />
        )}
        {label}
      </div>
      <div className="text-[11px] text-muted-foreground">{hint}</div>
    </motion.button>
  );
}
