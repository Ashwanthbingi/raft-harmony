import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { eventStreamUrl } from "@/lib/api";
import type { NodeDescriptor } from "@/lib/cluster-config";
import type { EventType, RaftEvent, Severity } from "@/lib/raft-types";

/**
 * Live consensus events, streamed from every node at once.
 *
 * Transport choice: Server-Sent Events. The task asks for WebSocket first, but
 * the Go module has no WebSocket dependency and this feed is strictly one-way
 * (node → browser), so SSE delivers the same real-time behaviour using only the
 * standard library — plus automatic reconnection and `Last-Event-ID` resume,
 * which the browser handles for us. Polling is not used for events at all.
 *
 * Each node keeps its own sequence counter, so events are de-duplicated on the
 * composite key `nodeId:seq` rather than on `seq` alone.
 */

/** Every event name the backend emits. EventSource only dispatches to
 *  `onmessage` for *unnamed* events, and the backend names all of them, so each
 *  type needs an explicit listener. Missing one would silently drop that
 *  category of event. */
const EVENT_TYPES: EventType[] = [
  "state_change",
  "term_change",
  "leader_change",
  "election_started",
  "election_won",
  "vote_granted",
  "vote_received",
  "replication",
  "replication_failed",
  "commit",
  "apply",
  "peer_up",
  "peer_down",
  "snapshot_created",
  "snapshot_installed",
  "membership_change",
  "client_write",
  "chaos",
  "node_started",
];

/** Events worth refreshing the whole cluster snapshot for. A steady stream of
 *  `replication` and `apply` events would otherwise invalidate the status query
 *  continuously under load. */
const STATE_CHANGING: ReadonlySet<EventType> = new Set<EventType>([
  "state_change",
  "term_change",
  "leader_change",
  "election_started",
  "election_won",
  "peer_up",
  "peer_down",
  "membership_change",
  "snapshot_created",
  "snapshot_installed",
  "chaos",
  "client_write",
  "commit",
]);

const MAX_EVENTS = 400;

export type StreamState = "connecting" | "open" | "error";

export interface UseClusterEventsResult {
  /** Newest first, capped at MAX_EVENTS. */
  events: RaftEvent[];
  /** Per-node stream health, keyed by node id. */
  streams: Record<string, StreamState>;
  /** True when at least one stream is open. */
  live: boolean;
  clear: () => void;
}

export interface UseClusterEventsOptions {
  /** Called when an event arrives that changes cluster state. Used to refresh
   *  the status query immediately instead of waiting for the next poll. */
  onStateChange?: () => void;
  enabled?: boolean;
}

export function useClusterEvents(
  nodes: NodeDescriptor[] | undefined,
  { onStateChange, enabled = true }: UseClusterEventsOptions = {},
): UseClusterEventsResult {
  const [events, setEvents] = useState<RaftEvent[]>([]);
  const [streams, setStreams] = useState<Record<string, StreamState>>({});

  // Kept in a ref so the effect below does not need to re-subscribe whenever the
  // caller re-creates its callback.
  const onStateChangeRef = useRef(onStateChange);
  onStateChangeRef.current = onStateChange;

  const seen = useRef(new Set<string>());

  // Re-subscribe only when the actual node list changes, not on every render.
  const nodeKey = (nodes ?? []).map((n) => `${n.id}@${n.baseUrl}`).join(",");

  useEffect(() => {
    if (!enabled || !nodes?.length) return;
    if (typeof EventSource === "undefined") return; // SSR pass

    const sources: EventSource[] = [];
    let refreshTimer: ReturnType<typeof setTimeout> | null = null;

    const scheduleRefresh = () => {
      if (refreshTimer) return;
      // Coalesce bursts: a leader change produces several events at once and
      // one refresh covers them all.
      refreshTimer = setTimeout(() => {
        refreshTimer = null;
        onStateChangeRef.current?.();
      }, 150);
    };

    for (const node of nodes) {
      const source = new EventSource(eventStreamUrl(node));
      sources.push(source);

      setStreams((prev) => ({ ...prev, [node.id]: "connecting" }));

      source.onopen = () => {
        setStreams((prev) => ({ ...prev, [node.id]: "open" }));
      };

      // The browser retries automatically; this only records that the stream is
      // currently down so the UI can say so instead of appearing merely quiet.
      source.onerror = () => {
        setStreams((prev) => ({
          ...prev,
          [node.id]: source.readyState === EventSource.CLOSED ? "error" : "connecting",
        }));
      };

      const handle = (raw: MessageEvent) => {
        let parsed: RaftEvent;
        try {
          parsed = JSON.parse(raw.data) as RaftEvent;
        } catch {
          return;
        }

        const key = `${parsed.nodeId}:${parsed.seq}:${parsed.timestamp}`;
        if (seen.current.has(key)) return;
        seen.current.add(key);

        setEvents((prev) => {
          const next = [parsed, ...prev];
          if (next.length <= MAX_EVENTS) return next;
          const trimmed = next.slice(0, MAX_EVENTS);
          // Keep the dedupe set bounded alongside the list.
          for (const dropped of next.slice(MAX_EVENTS)) {
            seen.current.delete(`${dropped.nodeId}:${dropped.seq}:${dropped.timestamp}`);
          }
          return trimmed;
        });

        if (STATE_CHANGING.has(parsed.type)) scheduleRefresh();
      };

      for (const type of EVENT_TYPES) source.addEventListener(type, handle as EventListener);
    }

    return () => {
      if (refreshTimer) clearTimeout(refreshTimer);
      for (const source of sources) source.close();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [nodeKey, enabled]);

  const clear = useCallback(() => {
    seen.current.clear();
    setEvents([]);
  }, []);

  const live = useMemo(() => Object.values(streams).some((s) => s === "open"), [streams]);

  return { events, streams, live, clear };
}

/** Tailwind classes for an event severity. Kept here so every surface that
 *  renders events colours them identically. */
export function severityClasses(severity: Severity): string {
  switch (severity) {
    case "success":
      return "text-emerald-400";
    case "warn":
      return "text-amber-400";
    case "error":
      return "text-rose-400";
    default:
      return "text-slate-400";
  }
}

/** The same severity mapping as a raw CSS colour, for SVG fills and inline
 *  styles where a Tailwind class cannot be applied. */
export function severityColor(severity: Severity): string {
  switch (severity) {
    case "success":
      return "var(--success)";
    case "warn":
      return "var(--warning)";
    case "error":
      return "var(--destructive)";
    default:
      return "var(--primary)";
  }
}

export function formatEventTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "--:--:--";
  return d.toLocaleTimeString([], { hour12: false });
}
