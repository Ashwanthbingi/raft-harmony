import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import {
  fetchKvEntries,
  fetchRaftLog,
  leaderDescriptor,
  probeCluster,
  type ClusterProbe,
  type NodeProbe,
  type OnlineNodeProbe,
  type WriteTarget,
} from "@/lib/api";
import {
  fallbackClusterConfig,
  getClusterConfig,
  type ClusterConfig,
  type NodeDescriptor,
} from "@/lib/cluster-config";

/**
 * Polling interval for the cluster snapshot.
 *
 * The node heartbeats every 1000ms, so polling faster than that shows nothing
 * new. Instead of shortening the interval, the SSE stream (see use-events)
 * invalidates this query the moment anything actually happens, which is what
 * makes leader changes and writes appear without waiting for the next tick.
 */
const CLUSTER_POLL_MS = 2_000;

export const clusterKeys = {
  config: ["cluster", "config"] as const,
  probe: (nodes: NodeDescriptor[]) =>
    ["cluster", "probe", nodes.map((n) => `${n.id}@${n.baseUrl}`).join(",")] as const,
  log: (baseUrl: string, limit: number) => ["cluster", "log", baseUrl, limit] as const,
  kv: (baseUrl: string, limit: number, offset: number) =>
    ["cluster", "kv", baseUrl, limit, offset] as const,
};

/** Resolves the cluster layout from the server at runtime. */
export function useClusterConfig() {
  return useQuery<ClusterConfig>({
    queryKey: clusterKeys.config,
    queryFn: async () => {
      try {
        return await getClusterConfig();
      } catch {
        // Static hosting, or the server function route is unavailable. The
        // build-time variable and localhost defaults still get us somewhere.
        return fallbackClusterConfig();
      }
    },
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
}

/**
 * Live state of every configured node.
 *
 * `throwOnError` is deliberately off and the query never rejects: an
 * unreachable node is data, not an error, and is carried inside the result as
 * an `unreachable` probe. That is what stops the UI ever rendering a down node
 * as a healthy one with zeroed counters.
 */
export function useCluster(nodes: NodeDescriptor[] | undefined) {
  const list = nodes ?? [];

  return useQuery<ClusterProbe>({
    queryKey: clusterKeys.probe(list),
    queryFn: ({ signal }) => probeCluster(list, signal),
    enabled: list.length > 0,
    refetchInterval: CLUSTER_POLL_MS,
    refetchIntervalInBackground: false,
    // Keep the previous snapshot visible while refetching so the dashboard does
    // not flash empty every two seconds.
  });
}

/** Imperatively refresh the cluster snapshot — used by Refresh buttons and by
 *  the event stream when something happens. */
export function useRefreshCluster(nodes: NodeDescriptor[] | undefined) {
  const queryClient = useQueryClient();
  const key = clusterKeys.probe(nodes ?? []);

  return useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: key });
  }, [queryClient, key.join("|")]); // eslint-disable-line react-hooks/exhaustive-deps
}

/** Bundles everything a write needs: where the leader is, and how to find it
 *  again if leadership moves mid-request. */
export function useWriteTarget(
  nodes: NodeDescriptor[] | undefined,
  probe: ClusterProbe | undefined,
): WriteTarget {
  return useMemo(
    () => ({ preferred: leaderDescriptor(probe), all: nodes ?? [], probe }),
    [nodes, probe],
  );
}

/** The replicated log as one node sees it. */
export function useRaftLog(node: NodeDescriptor | null, limit = 50, enabled = true) {
  return useQuery({
    queryKey: node ? clusterKeys.log(node.baseUrl, limit) : ["cluster", "log", "none"],
    queryFn: ({ signal }) => fetchRaftLog(node!, limit, signal),
    enabled: enabled && !!node,
    refetchInterval: CLUSTER_POLL_MS,
  });
}

/** The key/value contents of one node's state machine. */
export function useKvEntries(node: NodeDescriptor | null, limit = 50, offset = 0, enabled = true) {
  return useQuery({
    queryKey: node ? clusterKeys.kv(node.baseUrl, limit, offset) : ["cluster", "kv", "none"],
    queryFn: ({ signal }) => fetchKvEntries(node!, limit, offset, signal),
    enabled: enabled && !!node,
    refetchInterval: CLUSTER_POLL_MS,
  });
}

// ---------------------------------------------------------------------------
// Derived views
// ---------------------------------------------------------------------------

/**
 * The five states the task requires the UI to be able to express. They are
 * derived only from what the probe actually observed.
 */
export type ClusterCondition =
  | "loading" // no answer yet
  | "connected" // quorum present, a leader is elected
  | "degraded" // reachable, but leaderless or short of quorum
  | "unavailable" // no node answered at all
  | "unknown"; // answered, but no node can vouch for quorum

export interface ClusterSummary {
  condition: ClusterCondition;
  detail: string;
  leader: OnlineNodeProbe | null;
  term: number | null;
  reachable: number;
  configured: number;
  quorumSize: number | null;
  committedIndex: number | null;
  /** Keys as reported by the leader; null when there is no leader to ask. */
  keys: number | null;
  splitView: boolean;
}

export function summariseCluster(
  probe: ClusterProbe | undefined,
  isLoading: boolean,
): ClusterSummary {
  if (!probe) {
    return {
      condition: isLoading ? "loading" : "unknown",
      detail: isLoading ? "Contacting nodes…" : "No cluster data yet.",
      leader: null,
      term: null,
      reachable: 0,
      configured: 0,
      quorumSize: null,
      committedIndex: null,
      keys: null,
      splitView: false,
    };
  }

  const online = probe.nodes.filter(
    (n): n is Extract<NodeProbe, { status: "online" }> => n.status === "online",
  );

  // Terms are the cluster's own notion of "most recent". The highest one any
  // reachable node reports is the best view available from here.
  const term = online.length ? Math.max(...online.map((n) => n.snapshot.raft.term)) : null;
  const quorumSize = online.length ? online[0].snapshot.raft.quorumSize : null;
  const splitView = probe.leaderClaims.length > 1;

  let condition: ClusterCondition;
  let detail: string;

  if (probe.reachable === 0) {
    condition = "unavailable";
    detail = `No node answered. All ${probe.configured} configured nodes are unreachable.`;
  } else if (splitView) {
    condition = "degraded";
    detail = `${probe.leaderClaims.length} nodes claim leadership (${probe.leaderClaims.join(", ")}); the cluster view has diverged.`;
  } else if (!probe.leader) {
    condition = "degraded";
    detail =
      probe.reachable < probe.configured
        ? `No leader elected. ${probe.reachable} of ${probe.configured} nodes reachable.`
        : "No leader elected — an election is in progress.";
  } else if (probe.leader.snapshot.raft.quorum === "no") {
    condition = "degraded";
    detail = `Leader ${probe.leader.snapshot.raft.nodeId} cannot reach a quorum (${probe.leader.snapshot.raft.quorumSize} of ${probe.leader.snapshot.raft.clusterSize} needed); writes will not commit.`;
  } else if (probe.leader.snapshot.raft.quorum === "unknown") {
    condition = "unknown";
    detail = "Quorum cannot be determined from any reachable node.";
  } else {
    condition = "connected";
    detail =
      probe.reachable === probe.configured
        ? `All ${probe.configured} nodes reachable; ${probe.leader.snapshot.raft.nodeId} is leader.`
        : `${probe.reachable} of ${probe.configured} nodes reachable; ${probe.leader.snapshot.raft.nodeId} is leader and holds quorum.`;
  }

  return {
    condition,
    detail,
    leader: probe.leader,
    term,
    reachable: probe.reachable,
    configured: probe.configured,
    quorumSize,
    committedIndex: probe.leader ? probe.leader.snapshot.raft.commitIndex : null,
    keys: probe.leader ? probe.leader.snapshot.kv.keys : null,
    splitView,
  };
}
