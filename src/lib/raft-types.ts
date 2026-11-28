/**
 * TypeScript mirrors of the JSON the Go node actually serves.
 *
 * These types are transcribed from the `json:"..."` tags on the Go structs, so
 * that a field appearing here is a field the backend genuinely produces:
 *
 *   RaftStatus / PeerStatus / ChaosStatus / LogPage  -> raft/observability.go
 *   Event                                            -> raft/events.go
 *   KvStats / OpRecord                               -> kv/store.go
 *   NodeSnapshot / RuntimeStats / HealthVerdict      -> cmd/node/api.go
 *
 * Nothing here is optional "just in case". If a field is optional below it is
 * because the backend legitimately omits it.
 */

/** Tri-state. A follower sends no RPCs, so it cannot observe peer reachability
 *  and honestly reports "unknown" rather than guessing "yes". */
export type Quorum = "yes" | "no" | "unknown";

export type RaftRole = "Leader" | "Follower" | "Candidate";

export type HealthStatus = "healthy" | "degraded" | "unavailable";

export interface PeerStatus {
  address: string;
  nextIndex: number;
  matchIndex: number;
  lag: number;
  reachable: boolean;
  everContacted: boolean;
  /** -1 when this peer has never been contacted. */
  lastContactMsAgo: number;
  lastRttMs: number;
  appendEntriesSent: number;
  appendEntriesFailed: number;
  entriesReplicated: number;
  votesRequested: number;
  votesGranted: number;
  /** True when chaos injection is currently dropping traffic to/from this peer. */
  blocked: boolean;
}

export interface ChaosStatus {
  enabled: boolean;
  paused: boolean;
  blockedPeers: string[];
}

export interface RaftStatus {
  nodeId: string;
  raftAddr: string;
  httpAddr: string;

  state: RaftRole;
  isLeader: boolean;
  term: number;
  votedFor: string;
  leaderId: string;

  commitIndex: number;
  lastApplied: number;
  lastLogIndex: number;
  lastLogTerm: number;
  inMemoryLogLength: number;
  lastIncludedIndex: number;
  lastIncludedTerm: number;
  pendingApply: number;

  electionsStarted: number;
  electionsWon: number;
  leaderChanges: number;
  termChanges: number;
  /** -1 when the leader has never changed on this node. */
  msSinceLeaderChange: number;
  msSinceLeaderContact: number;
  electionTimeoutMinMs: number;
  electionTimeoutMaxMs: number;
  heartbeatIntervalMs: number;
  campaignSuppressedUntil?: string;

  clusterSize: number;
  quorumSize: number;
  quorum: Quorum;
  peers: PeerStatus[];

  uptimeSeconds: number;
  eventsLastSeq: number;
  eventListeners: number;
  chaos: ChaosStatus;
}

export interface OpRecord {
  op: string;
  key: string;
  value?: string;
  found: boolean;
  latencyMs: number;
  at: string;
  source: string;
}

export interface KvStats {
  keys: number;
  totalBytes: number;
  gets: number;
  getHits: number;
  getMisses: number;
  sets: number;
  deletes: number;
  deleteMisses: number;
  avgReadLatencyMs: number;
  avgWriteLatencyMs: number;
  readSamples: number;
  writeSamples: number;
  recentOps: OpRecord[];
}

/**
 * What the Go runtime can actually measure about the process.
 *
 * Deliberately absent: CPU %, disk utilisation, network throughput. The Go
 * standard library cannot measure those portably and this project has no
 * system-stats dependency, so the dashboard shows none of them rather than
 * inventing plausible-looking numbers.
 */
export interface RuntimeStats {
  goroutines: number;
  numCpu: number;
  goVersion: string;
  heapAllocBytes: number;
  heapSysBytes: number;
  stackSysBytes: number;
  totalAllocBytes: number;
  numGc: number;
  gcPauseTotalMs: number;
}

export interface StorageInfo {
  path: string;
  /** -1 when the file could not be stat'ed. */
  sizeBytes: number;
  persistedEntries: number;
  persistedTerm: number;
  persistedVotedFor: string;
}

export interface HealthVerdict {
  status: HealthStatus;
  reason: string;
}

/** The document served by GET /api/node. */
export interface NodeSnapshot {
  ok: true;
  nodeId: string;
  timestamp: string;
  health: HealthVerdict;
  raft: RaftStatus;
  kv: KvStats;
  runtime: RuntimeStats;
  storage: StorageInfo;
}

export type EventType =
  | "state_change"
  | "term_change"
  | "leader_change"
  | "election_started"
  | "election_won"
  | "vote_granted"
  | "vote_received"
  | "replication"
  | "replication_failed"
  | "commit"
  | "apply"
  | "peer_up"
  | "peer_down"
  | "snapshot_created"
  | "snapshot_installed"
  | "membership_change"
  | "client_write"
  | "chaos"
  | "node_started";

export type Severity = "info" | "success" | "warn" | "error";

export interface RaftEvent {
  seq: number;
  timestamp: string;
  nodeId: string;
  type: EventType;
  severity: Severity;
  message: string;
  term: number;
  fields?: Record<string, unknown>;
}

export interface LogEntryView {
  index: number;
  term: number;
  command: string;
  op: string;
  key: string;
  value: string;
  committed: boolean;
  applied: boolean;
}

export interface LogPage {
  nodeId: string;
  entries: LogEntryView[];
  firstIndex: number;
  lastIndex: number;
  commitIndex: number;
  lastApplied: number;
  lastIncludedIndex: number;
  totalInMemory: number;
  /** True when earlier entries were compacted into a snapshot and are gone. */
  truncated: boolean;
}

export interface KvEntriesPage {
  ok: true;
  nodeId: string;
  entries: Record<string, string>;
  count: number;
  total: number;
  offset: number;
  limit: number;
  hasMore: boolean;
  /** False means these values came from a follower and may lag the leader. */
  servedByLeader: boolean;
  lastApplied: number;
}

export interface GetResult {
  ok: true;
  nodeId: string;
  key: string;
  value: string;
  found: boolean;
  latencyMs: number;
  /** True only after a committed read barrier; local reads on any role may be stale. */
  linearizable: boolean;
  servedBy: string;
  lastApplied: number;
}

export interface WriteResult {
  ok: true;
  nodeId: string;
  key: string;
  value?: string;
  existed?: boolean;
  index: number;
  term: number;
  latencyMs: number;
  durable: true;
}

export interface SnapshotResult {
  ok: true;
  nodeId: string;
  lastIncludedIndex: number;
  lastIncludedTerm: number;
  sizeBytes: number;
  entriesRemaining: number;
  durationMs: number;
}

export interface MembershipResult {
  ok: true;
  nodeId: string;
  peerId: string;
  address?: string;
  index: number;
  term: number;
  action: "ADD" | "REMOVE";
  clusterSize: number;
  quorumSize: number;
}

export interface ChaosResult {
  ok: true;
  nodeId: string;
  action: string;
  chaos: ChaosStatus;
  state: RaftRole;
  term: number;
  leaderId: string;
}

/**
 * Machine-readable failure codes emitted by the backend, plus two the client
 * raises itself. The UI branches on these instead of on message text.
 */
export type ApiErrorCode =
  | "HTTP_ERROR"
  | "NOT_LEADER"
  | "NO_LEADER"
  | "NOT_APPLIED"
  | "INVALID_KEY"
  | "INVALID_VALUE"
  | "INVALID_BODY"
  | "CHAOS_DISABLED"
  | "CHAOS_FAILED"
  | "SNAPSHOT_REFUSED"
  | "NOTHING_TO_SNAPSHOT"
  | "MEMBERSHIP_FAILED"
  | "STREAMING_UNSUPPORTED"
  | "METHOD_NOT_ALLOWED"
  /** Client-side: the fetch never reached the node (down, CORS, DNS). */
  | "UNREACHABLE"
  /** Client-side: the request exceeded the local timeout. */
  | "TIMEOUT";
