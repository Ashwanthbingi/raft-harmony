/**
 * The dashboard's only channel to the cluster.
 *
 * Two rules drive the shape of this module:
 *
 *  1. Every value it returns came from a node. There are no defaults, no
 *     placeholder nodes and no optimistic assumptions — if a node cannot be
 *     reached, callers get an explicit `unreachable` probe rather than a
 *     plausible-looking zero.
 *  2. Failures are typed. The backend attaches a machine-readable `code` to
 *     every error body, so the UI can distinguish "this node is a follower"
 *     from "this node is down" from "no leader exists" without string matching.
 *
 * The browser talks to each node directly rather than through a gateway. The
 * nodes already serve permissive CORS headers, and a gateway would have to
 * invent an availability story of its own.
 */

import type {
  ApiErrorCode,
  ChaosResult,
  GetResult,
  KvEntriesPage,
  LogPage,
  MembershipResult,
  NodeSnapshot,
  RaftEvent,
  SnapshotResult,
  WriteResult,
} from "./raft-types";
import type { NodeDescriptor } from "./cluster-config";

/** A failure that carries enough structure for the UI to react to it. */
export class ApiError extends Error {
  readonly code: ApiErrorCode;
  readonly status: number;
  readonly nodeId?: string;
  readonly leaderId?: string;
  readonly extra: Record<string, unknown>;

  constructor(
    code: ApiErrorCode,
    message: string,
    status = 0,
    extra: Record<string, unknown> = {},
  ) {
    super(message);
    this.name = "ApiError";
    this.code = code;
    this.status = status;
    this.extra = extra;
    this.nodeId = typeof extra.nodeId === "string" ? extra.nodeId : undefined;
    this.leaderId = typeof extra.leaderId === "string" ? extra.leaderId : undefined;
  }

  /** True when the node itself could not be contacted, as opposed to the node
   *  answering with a refusal. */
  get isUnreachable(): boolean {
    return this.code === "UNREACHABLE" || this.code === "TIMEOUT";
  }
}

/** Default per-request budget. Writes wait on Raft commit+apply, so they get
 *  longer than the backend's own 10s apply timeout allows for. */
const DEFAULT_TIMEOUT_MS = 5_000;
const WRITE_TIMEOUT_MS = 15_000;

interface RequestOptions {
  method?: string;
  body?: unknown;
  timeoutMs?: number;
  signal?: AbortSignal;
}

async function request<T>(baseUrl: string, path: string, opts: RequestOptions = {}): Promise<T> {
  const { method = "GET", body, timeoutMs = DEFAULT_TIMEOUT_MS, signal } = opts;

  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  // Let a caller-supplied signal (react-query cancellation) also abort us.
  const onAbort = () => controller.abort();
  signal?.addEventListener("abort", onAbort);
  if (signal?.aborted) controller.abort();

  let response: Response;
  let text: string;
  try {
    response = await fetch(`${baseUrl}${path}`, {
      method,
      signal: controller.signal,
      headers: body === undefined ? undefined : { "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    text = await response.text();
  } catch (err) {
    // fetch() rejects for network failure, CORS rejection and abort alike, and
    // the browser deliberately does not say which. "Unreachable" is the honest
    // summary; the caller shows it as Unavailable, never as 0 or Healthy.
    const aborted = controller.signal.aborted;
    throw new ApiError(
      aborted ? "TIMEOUT" : "UNREACHABLE",
      aborted
        ? `${baseUrl} did not respond within ${timeoutMs}ms`
        : `${baseUrl} is unreachable (${err instanceof Error ? err.message : "network error"})`,
      0,
    );
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", onAbort);
  }

  let payload: Record<string, unknown> | null = null;
  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }

  if (!response.ok) {
    const code = typeof payload?.code === "string" ? (payload.code as ApiErrorCode) : "HTTP_ERROR";
    const message = String(
      payload?.message ?? payload?.error ?? (text || `HTTP ${response.status}`),
    );
    throw new ApiError(code, message, response.status, payload ?? {});
  }

  return payload as T;
}

// ---------------------------------------------------------------------------
// Per-node reads
// ---------------------------------------------------------------------------

export function fetchNodeSnapshot(node: NodeDescriptor, signal?: AbortSignal) {
  return request<NodeSnapshot>(node.baseUrl, "/api/node", { signal });
}

export function fetchRaftLog(node: NodeDescriptor, limit = 100, signal?: AbortSignal) {
  return request<LogPage>(node.baseUrl, `/api/raft/log?limit=${limit}`, { signal });
}

export function fetchKvEntries(
  node: NodeDescriptor,
  limit = 100,
  offset = 0,
  signal?: AbortSignal,
) {
  return request<KvEntriesPage>(node.baseUrl, `/api/kv/entries?limit=${limit}&offset=${offset}`, {
    signal,
  });
}

export function fetchEvents(node: NodeDescriptor, limit = 200, since = 0, signal?: AbortSignal) {
  return request<{ ok: true; nodeId: string; events: RaftEvent[]; count: number; lastSeq: number }>(
    node.baseUrl,
    `/api/events?limit=${limit}&since=${since}`,
    { signal },
  );
}

// ---------------------------------------------------------------------------
// Cluster probe
// ---------------------------------------------------------------------------

/**
 * One node's observed condition. `online` and `unreachable` are kept as
 * separate variants on purpose: there is no field combination that could make
 * an unreachable node look like a healthy one with zeroed counters.
 */
export type NodeProbe =
  | { id: string; baseUrl: string; status: "online"; snapshot: NodeSnapshot; at: number }
  | { id: string; baseUrl: string; status: "unreachable"; error: ApiError; at: number };

/** The narrowed variant. Fields like `leader` use this so that consumers get a
 *  guaranteed snapshot rather than having to re-narrow at every call site. */
export type OnlineNodeProbe = Extract<NodeProbe, { status: "online" }>;

export interface ClusterProbe {
  nodes: NodeProbe[];
  /** The node that reports itself leader. Null when none does — which is the
   *  true state during an election, and is shown as such. */
  leader: OnlineNodeProbe | null;
  /** How many nodes answered at all. */
  reachable: number;
  /** Configured cluster size, from the dashboard's node list. */
  configured: number;
  /** Nodes that answered and claim leadership. More than one means the views
   *  have genuinely diverged (different terms) and the UI flags it. */
  leaderClaims: string[];
  at: number;
}

export async function probeCluster(
  nodes: NodeDescriptor[],
  signal?: AbortSignal,
): Promise<ClusterProbe> {
  const at = Date.now();

  const probes = await Promise.all(
    nodes.map(async (node): Promise<NodeProbe> => {
      try {
        const snapshot = await fetchNodeSnapshot(node, signal);
        return { id: node.id, baseUrl: node.baseUrl, status: "online", snapshot, at };
      } catch (err) {
        const error =
          err instanceof ApiError
            ? err
            : new ApiError("UNREACHABLE", err instanceof Error ? err.message : String(err));
        return { id: node.id, baseUrl: node.baseUrl, status: "unreachable", error, at };
      }
    }),
  );

  const online = probes.filter(
    (p): p is Extract<NodeProbe, { status: "online" }> => p.status === "online",
  );
  const claims = online.filter((p) => p.snapshot.raft.isLeader);

  // With more than one claim, the highest term wins — that is the same rule the
  // cluster itself applies, and it resolves the split view rather than picking
  // arbitrarily as the old code did with `results[0]`.
  const leader =
    claims.length === 0
      ? null
      : claims.reduce((best, p) => (p.snapshot.raft.term > best.snapshot.raft.term ? p : best));

  return {
    nodes: probes,
    leader,
    reachable: online.length,
    configured: nodes.length,
    leaderClaims: claims.map((p) => p.id),
    at,
  };
}

/** Resolves the node descriptor for whichever node currently leads. */
export function leaderDescriptor(probe: ClusterProbe | undefined): NodeDescriptor | null {
  if (!probe?.leader) return null;
  return { id: probe.leader.id, baseUrl: probe.leader.baseUrl };
}

/** Maps a Raft address (host:9001) back to the configured node it belongs to,
 *  using the addresses the nodes themselves report. */
export function resolveByRaftAddr(probe: ClusterProbe | undefined, raftAddr: string) {
  if (!probe) return null;
  for (const p of probe.nodes) {
    if (p.status === "online" && p.snapshot.raft.raftAddr === raftAddr) return p;
  }
  return null;
}

// ---------------------------------------------------------------------------
// Client operations
//
// Writes must go to the leader. `writeToLeader` sends to the node the caller
// believes leads and, on a NOT_LEADER refusal, follows the leaderId the node
// reported — once. It never silently reports success for a write that was
// refused.
// ---------------------------------------------------------------------------

export interface WriteTarget {
  /** Where to try first, usually the known leader. */
  preferred: NodeDescriptor | null;
  /** Every configured node, used to follow a NOT_LEADER redirect. */
  all: NodeDescriptor[];
  /** Probe used to map a reported leaderId onto a descriptor. */
  probe?: ClusterProbe;
}

function descriptorForId(target: WriteTarget, id: string): NodeDescriptor | null {
  const direct = target.all.find((n) => n.id === id);
  if (direct) return direct;
  // The leader id may not match a configured id (a node added at runtime).
  // Fall back to the probe, which carries each node's self-reported id.
  const probed = target.probe?.nodes.find(
    (p) => p.status === "online" && p.snapshot.raft.nodeId === id,
  );
  return probed ? { id: probed.id, baseUrl: probed.baseUrl } : null;
}

async function writeToLeader<T>(
  target: WriteTarget,
  run: (node: NodeDescriptor) => Promise<T>,
): Promise<T> {
  const first = target.preferred ?? target.all[0];
  if (!first) {
    throw new ApiError("NO_LEADER", "no nodes are configured for this dashboard");
  }

  try {
    return await run(first);
  } catch (err) {
    if (!(err instanceof ApiError)) throw err;

    // Follow exactly one redirect. A second refusal means leadership is moving
    // faster than we can chase it, and the user should see that.
    if (err.code === "NOT_LEADER" && err.leaderId) {
      const next = descriptorForId(target, err.leaderId);
      if (next && next.baseUrl !== first.baseUrl) return run(next);
    }

    // A network error can follow a committed write. Without a request ID, do not replay it.
    throw err;
  }
}

export function kvGet(node: NodeDescriptor, key: string, signal?: AbortSignal) {
  return request<GetResult>(node.baseUrl, `/get?key=${encodeURIComponent(key)}`, { signal });
}

export function kvSet(target: WriteTarget, key: string, value: string) {
  return writeToLeader(target, (node) =>
    request<WriteResult>(node.baseUrl, "/set", {
      method: "POST",
      body: { key, value },
      timeoutMs: WRITE_TIMEOUT_MS,
    }),
  );
}

export function kvDelete(target: WriteTarget, key: string) {
  return writeToLeader(target, (node) =>
    request<WriteResult>(node.baseUrl, "/delete", {
      method: "POST",
      body: { key },
      timeoutMs: WRITE_TIMEOUT_MS,
    }),
  );
}

// ---------------------------------------------------------------------------
// Administration
// ---------------------------------------------------------------------------

/** Compacts the log on one specific node. Snapshotting is per-node state, so
 *  this deliberately does not redirect to the leader. */
export function triggerSnapshot(node: NodeDescriptor) {
  return request<SnapshotResult>(node.baseUrl, "/api/snapshot", {
    method: "POST",
    timeoutMs: WRITE_TIMEOUT_MS,
  });
}

export function addPeer(target: WriteTarget, id: string, addr: string) {
  return writeToLeader(target, (node) =>
    request<MembershipResult>(node.baseUrl, "/add-peer", {
      method: "POST",
      body: { id, addr },
      timeoutMs: WRITE_TIMEOUT_MS,
    }),
  );
}

export function removePeer(target: WriteTarget, id: string) {
  return writeToLeader(target, (node) =>
    request<MembershipResult>(node.baseUrl, "/remove-peer", {
      method: "POST",
      body: { id },
      timeoutMs: WRITE_TIMEOUT_MS,
    }),
  );
}

// ---------------------------------------------------------------------------
// Failure injection
//
// These endpoints only exist when the node was started with -enable-chaos. A
// node that was not returns 403 CHAOS_DISABLED, and the UI disables the
// controls rather than letting them fail on click.
// ---------------------------------------------------------------------------

export function chaosPause(node: NodeDescriptor) {
  return request<ChaosResult>(node.baseUrl, "/chaos/pause", { method: "POST" });
}

export function chaosResume(node: NodeDescriptor) {
  return request<ChaosResult>(node.baseUrl, "/chaos/resume", { method: "POST" });
}

export function chaosStepDown(node: NodeDescriptor) {
  return request<ChaosResult>(node.baseUrl, "/chaos/step-down", { method: "POST" });
}

/** `peers` accepts peer Raft addresses (blocks outbound RPCs to them) and peer
 *  node ids (blocks inbound RPCs from them). Passing both directions is what
 *  makes a partition symmetric. */
export function chaosPartition(node: NodeDescriptor, peers: string[]) {
  return request<ChaosResult>(node.baseUrl, "/chaos/partition", {
    method: "POST",
    body: { peers },
  });
}

/** An empty `peers` list heals every block on that node. */
export function chaosHeal(node: NodeDescriptor, peers: string[] = []) {
  return request<ChaosResult>(node.baseUrl, "/chaos/heal", {
    method: "POST",
    body: { peers },
  });
}

/** URL of a node's live event stream. Used by the SSE hook. */
export function eventStreamUrl(node: NodeDescriptor, since = 0): string {
  return `${node.baseUrl}/api/events/stream${since ? `?since=${since}` : ""}`;
}
