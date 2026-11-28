import { createContext, useContext, useMemo, type ReactNode } from "react";

import {
  summariseCluster,
  useCluster,
  useClusterConfig,
  useRefreshCluster,
  useWriteTarget,
  type ClusterSummary,
} from "@/hooks/use-cluster";
import { useClusterEvents, type StreamState } from "@/hooks/use-events";
import type { ClusterProbe, OnlineNodeProbe, WriteTarget } from "@/lib/api";
import type { ClusterConfig, NodeDescriptor } from "@/lib/cluster-config";
import type { RaftEvent } from "@/lib/raft-types";

/**
 * One cluster connection for the whole app.
 *
 * Before this existed, several components each ran their own `setInterval`
 * against the same nodes, and the Failure Lab kept a second, contradictory copy
 * of cluster state. Centralising has two concrete effects: every panel shows
 * the same snapshot taken at the same instant, and exactly one SSE connection
 * is opened per node instead of one per component that wanted events.
 */

interface ClusterContextValue {
  config: ClusterConfig | undefined;
  configLoading: boolean;
  nodes: NodeDescriptor[];

  probe: ClusterProbe | undefined;
  summary: ClusterSummary;
  isLoading: boolean;
  /** True while a refetch is in flight over an existing snapshot. */
  isRefreshing: boolean;
  refresh: () => void;

  writeTarget: WriteTarget;
  leader: OnlineNodeProbe | null;

  events: RaftEvent[];
  streams: Record<string, StreamState>;
  eventsLive: boolean;
  clearEvents: () => void;

  /** True when at least one node was started with -enable-chaos. The Failure
   *  Lab disables its controls otherwise instead of offering buttons that
   *  would be refused. */
  chaosAvailable: boolean;
}

const ClusterContext = createContext<ClusterContextValue | null>(null);

export function ClusterProvider({ children }: { children: ReactNode }) {
  const configQuery = useClusterConfig();
  const nodes = configQuery.data?.nodes ?? [];

  const clusterQuery = useCluster(nodes);
  const refresh = useRefreshCluster(nodes);

  // The event stream drives the refresh, so a leader change or a write shows up
  // immediately rather than on the next 2s poll tick.
  const { events, streams, live, clear } = useClusterEvents(nodes, {
    onStateChange: refresh,
    enabled: nodes.length > 0,
  });

  const probe = clusterQuery.data;
  const summary = useMemo(
    () => summariseCluster(probe, clusterQuery.isLoading),
    [probe, clusterQuery.isLoading],
  );
  const writeTarget = useWriteTarget(nodes, probe);

  const chaosAvailable = useMemo(
    () => (probe?.nodes ?? []).some((n) => n.status === "online" && n.snapshot.raft.chaos.enabled),
    [probe],
  );

  const value: ClusterContextValue = {
    config: configQuery.data,
    configLoading: configQuery.isLoading,
    nodes,
    probe,
    summary,
    isLoading: clusterQuery.isLoading,
    isRefreshing: clusterQuery.isFetching && !clusterQuery.isLoading,
    refresh,
    writeTarget,
    leader: summary.leader,
    events,
    streams,
    eventsLive: live,
    clearEvents: clear,
    chaosAvailable,
  };

  return <ClusterContext.Provider value={value}>{children}</ClusterContext.Provider>;
}

export function useClusterContext(): ClusterContextValue {
  const ctx = useContext(ClusterContext);
  if (!ctx) {
    throw new Error("useClusterContext must be used inside <ClusterProvider>");
  }
  return ctx;
}
