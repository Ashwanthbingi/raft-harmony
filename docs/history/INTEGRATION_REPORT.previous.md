> Historical evidence: superseded by docs/INTEGRATION_REPORT.md.

# Integration Report — React Dashboard ⇄ Raft Cluster

Scope: the whole repository at `C:\Users\Aswan\raft-harmony` — the Go Raft/KV
backend (`raft/`, `kv/`, `rpc/`, `metrics/`, `cmd/node/`) and the TanStack Start
dashboard (`src/`), plus Docker, Prometheus, Grafana and the run scripts.

The audit question was "is the dashboard actually connected to the backend?"
The answer was no. The Go consensus implementation is real, but most of what the
dashboard displayed was generated in the browser: hardcoded cluster state,
`Math.random()` resource meters, sine-wave charts, a scripted failure animation
and a fixed list of "consensus events". The Prometheus metrics were registered
and never incremented, and the Docker deployment could not have produced a
working cluster. This document records what was traced, what was replaced, what
was added, and — honestly — what was not verified.

---

## Verification status — read this first

Everything described below was **implemented but not executed**. This sandbox
has no Go toolchain, no Docker and no network access, so not one line of the Go
code here has been compiled, and the cluster has never been started.

Rule 12 of the task is *"Do not claim a feature works until you actually verify
it."* So nothing in this report claims to work. The word used throughout is
**Connected**, and it means exactly one thing:

> the data path was traced by reading every hop — component → hook → `src/lib/api.ts`
> → HTTP route in `cmd/node/api.go` → the Raft/KV/runtime value it reads — and
> every value displayed has a real source at the far end.

What closes the gap between "Connected" and "Verified" is `scripts/verify.sh`
(or `scripts/verify.ps1` on Windows), which builds, vets, unit-tests,
integration-tests, type-checks and validates the Docker config in one run, and
the sixteen integration subtests in `cmd/node/integration_test.go`, which start
real three-node clusters in-process and assert against real runtime state. See
[section E](#e-verification-results).

---

## A. Connected features

Every row below has been traced end to end. `NodeSnapshot` refers to the JSON
document served by `GET /api/node`; the TypeScript mirror of it lives in
`src/lib/raft-types.ts` and is transcribed field-by-field from the Go `json:`
tags, so a field that appears in the UI is a field the backend produces.

### Cluster information

| Feature | Frontend | Backend API | Actual data source | Status |
|---|---|---|---|---|
| Cluster condition (Loading / Connected / Degraded / Unavailable / Unknown) | `summariseCluster` in `src/hooks/use-cluster.ts`, rendered by `ConditionBadge` | `GET /api/node` on every configured node | Derived from the probe: nodes reachable, leader claims, and the leader's own `raft.quorum` verdict (`raft/observability.go`) | Connected |
| Node list and where it came from | `useClusterConfig` → `getClusterConfig` server function (`src/lib/cluster-config.ts`) | TanStack server function, executed by Nitro per request | `RAFT_NODES` env var at **runtime**, falling back to `VITE_RAFT_NODES`, then built-in localhost defaults | Connected |
| Nodes reachable / configured | `ClusterProbe.reachable` / `.configured` | `GET /api/node` | Count of nodes that answered at all | Connected |
| Leader identity | `probeCluster` in `src/lib/api.ts` | `GET /api/node` | `raft.isLeader` + `raft.leaderId`; with competing claims the highest `term` wins | Connected |
| Split-view warning (two leaders) | `summariseCluster` → `splitView` | `GET /api/node` | More than one reachable node reporting `isLeader` | Connected |
| Quorum size / cluster size / quorum verdict | `QuorumPill`, `ReplicationPeers` | `GET /api/node` | `raft.quorumSize`, `raft.clusterSize`, `raft.quorum` (`yes`/`no`/`unknown`) | Connected |
| Per-node health dot and reason | `HealthDot` in `src/components/telemetry.tsx` | `GET /api/node` (`health`), `GET /health` | `healthFrom()` in `cmd/node/api.go`: paused → `unavailable` (HTTP 503), leaderless/stale-contact/no-quorum → `degraded` | Connected |
| Node HTTP / Raft addresses | `NodeCard`, `ConfiguredNodes` | `GET /api/node` | `raft.httpAddr`, `raft.raftAddr` as the node advertises them | Connected |
| Cluster topology graph | `src/components/cluster-viz.tsx` | `GET /api/node` | Leader at centre; an edge is drawn only where the leader's own `peers[]` entry says `reachable` | Connected |

### Raft information

| Feature | Frontend | Backend API | Actual data source | Status |
|---|---|---|---|---|
| Election state (Leader / Follower / Candidate) | `RolePill` | `GET /api/node` | `rf.state` | Connected |
| Current term | `ClusterOverview`, `NodeCard` | `GET /api/node` | `rf.currentTerm` | Connected |
| `votedFor` | `NodeCard` | `GET /api/node` | `rf.votedFor` | Connected |
| Leader changes / term changes / elections started / elections won | `MetricsPanel`, `NodeCard` | `GET /api/node` | Counters maintained in `raft/election.go` | Connected |
| Time since last leader change / last leader contact | `NodeRow`, `NodeCard` | `GET /api/node` | `msSinceLeaderChange`, `msSinceLeaderContact` (`-1` when never) | Connected |
| Heartbeat interval and election-timeout window | `NodeCard` tooltips | `GET /api/node` | `heartbeatIntervalMs`, `electionTimeoutMinMs/MaxMs` — the real constants, not UI copy | Connected |
| Commit index / last applied | `ClusterOverview`, `ReplicationTimeline` | `GET /api/node`, `GET /api/raft/log` | `rf.commitIndex`, `rf.lastApplied` | Connected |
| Last log index / term, in-memory log length, snapshot boundary | `NodeCard` "Log" field | `GET /api/node` | `lastLogIndex`, `lastLogTerm`, `inMemoryLogLength`, `lastIncludedIndex/Term` | Connected |
| `nextIndex` / `matchIndex` per follower | `ReplicationPeers` | `GET /api/node` | The leader's own `nextIndex`/`matchIndex` maps (`raft/log.go`) | Connected |
| Replication progress bar per log entry | `ReplicationBar` | `GET /api/raft/log` + `GET /api/node` | Acks counted from peers whose `matchIndex >= entry.index` | Connected |
| Pending applies | `NodeCard` | `GET /api/node` | `commitIndex - lastApplied` measured inside the node | Connected |
| Replicated log explorer (index, term, op, key, committed, applied) | `ReplicationTimeline` in `src/routes/dashboard.tsx` | `GET /api/raft/log?limit=` | `rf.log` entries with per-entry `committed`/`applied` computed against the node's own indices; `truncated` set when a snapshot removed earlier entries | Connected |

### Key-value store

| Feature | Frontend | Backend API | Actual data source | Status |
|---|---|---|---|---|
| Key count | `ClusterOverview`, `NodeRow` | `GET /api/node` | `len(store.data)` (`kv/store.go`) | Connected |
| Total value bytes | `NodeCard` | `GET /api/node` | Summed key+value lengths | Connected |
| GET / SET / DELETE counts, hits, misses | `MetricsPanel` | `GET /api/node` | Counters incremented inside `kv.Store` | Connected |
| Mean read / write latency (+ sample counts) | `MetricsPanel` | `GET /api/node` | `TrackClientOp` in `kv/store.go`, called from the HTTP layer so a write's latency includes the full Raft commit-and-apply round trip | Connected |
| Recent operations feed | `RecentOperations` in `src/routes/operations.tsx` | `GET /api/node` (`kv.recentOps`) | Ring buffer of real operations with real timestamps and measured latencies | Connected |
| Stored keys browser, paginated | `KeyBrowser` in `src/routes/operations.tsx` | `GET /api/kv/entries?limit=&offset=` | The node's applied state machine; `servedByLeader` tells the UI whether the values may lag | Connected |
| Set key/value | `src/components/kv-operations.tsx` | `POST /set` | `rf.StartCommand` → replicate → commit → apply; response carries the real `index`/`term` | Connected |
| Get key | `src/components/kv-operations.tsx` | `GET /get?key=` | Local applied state; `linearizable` is `true` only when the answering node is the leader | Connected |
| Delete key | `src/components/kv-operations.tsx` | `POST /delete` | Same commit path as `SET`; `existed` reflects the pre-state | Connected |
| Write redirection when the target is not the leader | `writeToLeader` in `src/lib/api.ts` | `POST /set`, `POST /delete` | Backend returns `409 NOT_LEADER` with `leaderId`; the client follows it exactly once | Connected |

### Replication

| Feature | Frontend | Backend API | Actual data source | Status |
|---|---|---|---|---|
| Follower lag (entries) | `ReplicationPeers`, `MetricsPanel` | `GET /api/node` | `lastLogIndex - matchIndex` per peer | Connected |
| Peer reachability | `StatusDot` | `GET /api/node` | `reachable` = contacted within `3 × heartbeatInterval` (`raft/log.go`) | Connected |
| Last contact age and last RTT per peer | `ReplicationPeers` | `GET /api/node` | Measured around each AppendEntries RPC | Connected |
| AppendEntries sent / failed per peer | `ReplicationPeers` | `GET /api/node`, `/metrics` | Per-peer counters in `raft/log.go` | Connected |
| Entries replicated per peer | `ReplicationPeers` | `GET /api/node`, `/metrics` | Counted when a follower acknowledges | Connected |
| RequestVote sent / granted per peer | `ReplicationPeers` | `GET /api/node`, `/metrics` | Per-peer counters in `raft/election.go` | Connected |
| Blocked-peer marker (chaos active) | `ReplicationPeers`, `ClusterViz` | `GET /api/node` (`peers[].blocked`, `raft.chaos`) | The node's live chaos block list (`raft/chaos.go`) | Connected |

### Health and runtime

| Feature | Frontend | Backend API | Actual data source | Status |
|---|---|---|---|---|
| Goroutines | `NodeCard` | `GET /api/node` | `runtime.NumGoroutine()` | Connected |
| Heap allocated / reserved, total allocated | `NodeCard` | `GET /api/node` | `runtime.ReadMemStats` | Connected |
| GC count and cumulative pause | `NodeCard` | `GET /api/node` | `runtime.ReadMemStats` | Connected |
| Go version, CPU count | `NodeCard` tooltip | `GET /api/node` | `runtime.Version()`, `runtime.NumCPU()` | Connected |
| Uptime | `NodeCard`, `NodeRow` | `GET /api/node` | Process start time recorded by the node | Connected |
| Storage path and on-disk size | `NodeCard` "Store" field | `GET /api/node` | `os.Stat` on the node's bbolt file | Connected |
| Persisted term / votedFor / entry count | `NodeCard` tooltip, `/api/node` `storage` | `GET /api/node` | Read back out of bbolt (`raft/persistence.go`) | Connected |
| CPU %, disk utilisation, network throughput | **Removed** | — | No portable source exists — see [section D](#d-features-that-could-not-be-implemented) | Removed, documented |

### Logs and events

| Feature | Frontend | Backend API | Actual data source | Status |
|---|---|---|---|---|
| Live consensus feed (elections, votes, replication, commits, applies, peer up/down, snapshots, membership, chaos, client writes) | `useClusterEvents` in `src/hooks/use-events.ts` → `ConsensusFeed` | `GET /api/events/stream` (SSE, one stream per node) | `raft/events.go` — events are emitted from the consensus code paths themselves, each with a per-node sequence number, term and severity | Connected |
| Event backfill / replay | `fetchEvents` in `src/lib/api.ts` | `GET /api/events?limit=&since=` | The node's in-memory event ring | Connected |
| Per-node stream health (connecting / open / error) | `useClusterEvents` → `LiveBadge` | SSE readyState | The browser's `EventSource` state, not an assumption | Connected |
| Event filter box (⌘K) | `TopBar` in `src/routes/dashboard.tsx` | — | Filters the real event list and log lines client-side | Connected |
| Failure-lab event timeline | `src/components/failure-lab.tsx` | `GET /api/events/stream` | Same stream, filtered to consensus-relevant types | Connected |

### Charts

All charts are drawn by `Sparkline` (`src/components/telemetry.tsx`) over samples
collected by `useSeries` (`src/hooks/use-series.ts`). A Raft node exposes levels
and cumulative counters, not history, and there is no time-series store in the
browser path — so each chart records the values actually observed since the page
opened. Nothing is interpolated, smoothed or back-filled, and a series with
fewer than two samples renders as "collecting" rather than as a flat zero line.

| Chart | Plotted value | Backend API | Actual data source | Status |
|---|---|---|---|---|
| Write throughput (ops/s) | Rate of `kv.sets + kv.deletes` between two observations | `GET /api/node` | `rateOf()` over real samples; `null` (not `0`) until two samples span real time | Connected |
| Commit latency, mean (ms) | `kv.avgWriteLatencyMs` | `GET /api/node` | End-to-end write latency measured in the HTTP layer: accept → Raft commit → apply | Connected |
| Max follower lag (entries) | `max(peers[].lag)` | `GET /api/node` | Leader's `matchIndex` map | Connected |

### Controls (every button, dropdown and toggle)

| Control | Frontend | Backend API | What actually happens | Status |
|---|---|---|---|---|
| Kill node | `failure-lab.tsx` → `chaosPause` | `POST /chaos/pause` | The node stops sending and answering Raft RPCs; its `/health` turns `unavailable` (503) and the cluster re-elects | Connected |
| Restart node | `chaosResume` | `POST /chaos/resume` | The node resumes RPCs and catches up via AppendEntries | Connected |
| Network partition | `chaosPartition` | `POST /chaos/partition` | Blocks outbound RPCs by peer Raft address **and** inbound RPCs by sender node id, so the isolation is symmetric | Connected |
| Reconnect | `chaosHeal` | `POST /chaos/heal` (empty peer list) | Clears every block on that node | Connected |
| Trigger election | `chaosStepDown` | `POST /chaos/step-down` | The leader steps down and suppresses its own campaign for `2 × electionTimeoutMax`, forcing a real election | Connected (disabled unless the target is the leader) |
| Snapshot | `triggerSnapshot` | `POST /api/snapshot` | Serialises the state machine and compacts the log; returns the real `lastIncludedIndex`, size and duration. Not gated behind chaos — it is a legitimate admin action | Connected |
| Add node | `addPeer` | `POST /add-peer` | Replicates a real membership entry through Raft; returns the new cluster and quorum size | Connected |
| Remove node | `removePeer` | `POST /remove-peer` | Same, in reverse | Connected |
| Re-poll / Refresh (three places) | `useRefreshCluster` | re-issues `GET /api/node` to every node | Invalidates the react-query cache; the spinner reflects the real in-flight state | Connected |
| Target-node dropdown | `failure-lab.tsx` | — | Lists the probed nodes with their real state and shows `(stopped)` / `unreachable` | Connected |
| Sidebar section buttons | `Sidebar` in `dashboard.tsx` | — | Scroll to the corresponding section (they were inert) | Connected |
| Key browser pagination | `KeyBrowser` | `GET /api/kv/entries?offset=` | Real server-side paging, `hasMore` from the backend | Connected |
| Copy value | `kv-operations.tsx` | — | Clipboard write of the fetched value | Connected |
| Clear feed | `ConsensusFeed` | — | Clears the local buffer only; labelled as such | Connected |

When chaos is disabled on a node, the Kill/Partition/Trigger-election buttons
are **disabled with the reason shown** ("start the node with `-enable-chaos`")
rather than offered and then refused with a 403. Snapshot and Re-poll stay
available, because they do not need the flag.

### Refresh cadence

| Surface | Mechanism | Interval |
|---|---|---|
| Cluster probe (`/api/node` × N) | react-query `refetchInterval` | 2 s, paused when the tab is backgrounded |
| Raft log, KV entries | react-query `refetchInterval` | 2 s |
| Consensus events | SSE push | immediate |
| Cluster probe after a state-changing event | SSE listener invalidates the query | ~150 ms (coalesced) |
| Prometheus scrape | `prometheus.yml` | 15 s |

Leader change, follower down, node recovery, `PUT`, log replication and term
change all arrive as SSE events, and each one invalidates the cluster query, so
the dashboard updates without a manual refresh. Polling at 2 s exists only as a
floor for values that are levels rather than events (heap, lag, latency means);
the node heartbeats at 1 s, so polling faster would show nothing new.

---

## B. Previously mocked features

| Feature | Mock location | Replaced with | Status |
|---|---|---|---|
| Entire Failure Lab | `src/components/failure-lab.tsx` — a scripted `setTimeout` animation with its own `term` counter, five invented nodes and a fixed caption sequence that played identically with no backend running | Real `POST /chaos/*` calls against the selected node, with the aftermath read back from the cluster's own event stream and status poll | Replaced |
| Resource meters (CPU / Memory / Disk / Network) | `src/routes/dashboard.tsx` — `Math.random()` per render | Memory, goroutines and GC now come from `runtime.ReadMemStats`; disk size from `os.Stat` on the bbolt file. CPU, disk utilisation and network throughput were **removed** rather than faked — see section D | Replaced / removed |
| Sparkline charts | `src/routes/dashboard.tsx` — `Math.sin(i)` curves | `useSeries` + `rateOf` over values actually observed from the leader | Replaced |
| Animated throughput counter ("18,420 ops/s") | `src/routes/dashboard.tsx` | Write throughput computed as a real rate between two real observations; `—` until two samples exist | Replaced |
| Consensus event list | `src/routes/dashboard.tsx` — five hardcoded entries with fixed timestamps | SSE stream from `raft/events.go`, de-duplicated on `nodeId:seq` | Replaced |
| Node up/down state | `src/components/cluster-status.tsx` — `(node as any).isUp ?? true`, i.e. every node defaulted to up | `NodeProbe` is a discriminated union: `online` carries a snapshot, `unreachable` carries the error. There is no field combination that can render a dead node as a healthy one | Replaced |
| "Healthy" summary text | `src/components/cluster-status.tsx` — printed unconditionally | `summariseCluster` derives one of five explicit conditions from the probe | Replaced |
| Leader resolution | `src/lib/api.ts` — `results[0]` | Highest-term leadership claim, matching the rule the cluster itself applies | Fixed |
| Node address parsing | node spec split on `":"`, which turned `http://localhost:8001` into host `http` and port `NaN` | `parseNodeSpec` in `src/lib/cluster-config.ts`, splitting on the first `=` and parsing a real URL | Fixed |
| Cluster addresses frozen at build time | `import.meta.env.VITE_RAFT_NODES`, inlined into the client bundle by Vite — so the compose-level variable had no effect at all | `getClusterConfig` server function reading `RAFT_NODES` per request; the UI shows which source was used | Fixed |
| Sidebar navigation | `src/routes/dashboard.tsx` — seven buttons with no handler | Scroll the viewport to the corresponding section | Fixed |
| ⌘K hint and search box | `src/routes/dashboard.tsx` — decoration next to an input that filtered nothing | The shortcut focuses the input and the input filters events and log lines | Fixed |
| Landing-page hero badge | `src/routes/index.tsx` — "Cluster healthy · 5 nodes · Term 42", constant | Live condition, reachable/configured count and real term, or an explicit unavailable state | Replaced |
| Independent polling timers | several components each ran their own `setInterval` against their own state | One `ClusterProvider` (`src/components/cluster-provider.tsx`) owns the probe; components read from context | Fixed |
| Prometheus RPC / election counters | `metrics/metrics.go` — registered but never incremented, so every series was flat at zero | Instrumented at the call sites in `raft/election.go`, `raft/log.go`, `raft/raft.go` | Fixed |
| `kv_operations_failed_total` | referenced by `prometheus-rules.yml` but never registered, so the alert could never fire | Registered in `metrics/metrics.go` and incremented via `RecordKVFailure` at every refusal path in `cmd/node/api.go` | Fixed |

---

## C. Features added

**Backend — dashboard and observability APIs** (all new, in `cmd/node/api.go`):

| Endpoint | Purpose |
|---|---|
| `GET /api/node` | One document with the node's health verdict, full Raft status, KV stats, Go runtime stats and storage info. This is the dashboard's primary read. |
| `GET /api/raft/log?limit=` | The replicated log as this node holds it, with per-entry committed/applied flags and a `truncated` marker when a snapshot compacted earlier entries. |
| `GET /api/kv/entries?limit=&offset=` | Paginated view of the applied state machine, with `servedByLeader` so the UI can say whether the values may lag. |
| `GET /api/events?limit=&since=` | Replay of the node's event ring. |
| `GET /api/events/stream` | SSE stream of live consensus events, with `Last-Event-ID` resume. |
| `GET /health` | Machine-readable health verdict; returns 503 when the node is not participating. |
| `POST /api/snapshot` | Compacts the log against the current state machine and reports what it did. |
| `POST /chaos/pause` · `resume` · `partition` · `heal` · `step-down`, `GET /chaos/status` | Real failure injection, gated behind `-enable-chaos` (default **off**). |

**Backend — supporting packages:**

- `raft/observability.go` (new) — `Status()`, `PeerStatus`, the quorum verdict, and the log/page views the API serves. Snapshot-style reads that take the lock once rather than exposing internals.
- `raft/events.go` (new) — the event emitter: typed events with severity, term, per-node sequence numbers, a bounded ring and fan-out to SSE listeners.
- `raft/chaos.go` (new) — `dropOutbound`/`dropInbound` matching, pause/resume, and `ChaosStepDown` with campaign suppression.
- `metrics/metrics.go` — `KVOperationsFailed` + `RecordKVFailure` added; existing counters wired up at their call sites.
- `cmd/node/main.go` — env-var fallbacks for every flag, `-advertise_addr` (so a node can advertise a routable name while listening on `0.0.0.0`), and a guard that fails loudly on stray non-flag arguments instead of silently ignoring every flag after them.

**Frontend (new files):**

- `src/lib/raft-types.ts` — TypeScript mirrors of the Go JSON, transcribed from the struct tags.
- `src/lib/api.ts` — rewritten: typed `ApiError` with machine-readable codes, per-request timeouts, `probeCluster`, leader-following writes.
- `src/lib/cluster-config.ts` — runtime cluster configuration + `parseNodeSpec`.
- `src/hooks/use-cluster.ts` — probe, log, KV queries and `summariseCluster`.
- `src/hooks/use-events.ts` — SSE subscription to every node, de-duplication, stream health.
- `src/hooks/use-series.ts` — honest client-side time series and rate calculation.
- `src/components/cluster-provider.tsx` — single source of cluster state.
- `src/components/telemetry.tsx` — shared status primitives (`ConditionBadge`, `HealthDot`, `RolePill`, `QuorumPill`, `Sparkline`, `UnavailableNotice`, formatters that render `—` for unknown rather than `0`).

**Tests and tooling (new):**

- `cmd/node/cluster_test.go` — an in-process multi-node harness: each node gets its own bbolt directory, its own private Prometheus registry and a real gRPC listener plus `httptest` HTTP server, assembled in the same order as `main()`. Leader resolution is quorum-backed, so a deposed claimant cannot satisfy a test.
- `cmd/node/integration_test.go` — five top-level tests, sixteen subtests, covering leader election, replication to every node, KV over HTTP, consistency under load, dashboard API agreement with Raft state, the SSE stream, Prometheus counters actually increasing, follower failure and recovery, leader failure and rejoin, minority partition safety, and the chaos controls driving the real cluster.
- `scripts/verify.sh` / `scripts/verify.ps1` — one command that runs build, vet, unit tests, integration tests, frontend type check, frontend build and Docker config validation, continues through failures, and prints a PASS/FAIL/SKIP table.
- `npm run typecheck` — added so the verify scripts and any CI share one definition.

**Deployment (fixed, not added):**

- `docker-compose.yml` — node ids aligned to `node1/2/3` everywhere; the `command:` no longer repeats the binary (which had made `argv[1]` a non-flag argument, stopping `flag.Parse()` dead, so every flag was ignored and the three containers came up as three separate single-node clusters); each node has its own volume (bbolt takes an exclusive file lock); `-advertise_addr` set per node; the frontend gets `RAFT_NODES` at runtime.
- `docker-compose-monitoring.yml` — reduced from a drifted duplicate of the whole stack to a Prometheus + Grafana overlay, so the cluster has one definition.
- `Dockerfile`, `Dockerfile.dev`, `Dockerfile.frontend` — build the package rather than a single file, and copy the Nitro output correctly.
- `grafana-dashboards/` — provider config and dashboard JSON mounted as two separate files, because mounting the directory made Grafana try to parse the provider YAML as a dashboard.
- `scripts/start_cluster.sh` / `.ps1` — per-node data directories, `./cmd/node` package build, `--enable-chaos` for local development.

---

## D. Features that could not be implemented

Each item here is either genuinely blocked or deliberately removed. Nothing in
this list is faked in the UI.

**1. InstallSnapshot RPC (snapshot transfer to a lagging follower).**
`rpc/raft.proto` declares the RPC and both message types, but the generated
stubs in `rpc/raft_grpc.pb.go` do not contain it, and regenerating them needs
`protoc` + `protoc-gen-go-grpc`, which are not available here. Rather than
pretend, the code does two things: `GenerateSnapshot` refuses to compact past
the slowest follower's `matchIndex`, and if `replicateToPeer` ever finds a
follower needing a compacted index it emits a `replication_failed` event saying
snapshot transfer is unavailable instead of spinning silently
(`raft/log.go`, `cmd/node/api.go` `handleSnapshot`). The Snapshot button can
therefore legitimately return `409 SNAPSHOT_REFUSED`, and the UI shows that
message verbatim. **To finish this**: regenerate the stubs, implement the
handler, and remove the `matchIndex` guard.

**2. CPU utilisation, disk utilisation, network throughput.**
The Go standard library cannot measure these portably and this project has no
system-stats dependency (`gopsutil` or similar). The old dashboard drew all
three from `Math.random()`. They are now absent from the UI, with a comment at
the removal site in `src/routes/dashboard.tsx`. What *is* measurable is shown:
goroutines, heap allocated and reserved, total allocations, GC count and
cumulative pause, CPU count, and the real on-disk size of the bbolt file.

**3. WebSocket transport.**
The task asks for WebSocket first, SSE second. The Go module has no WebSocket
dependency, the feed is strictly one-way (node → browser), and SSE gives the
same real-time behaviour using only the standard library, plus free automatic
reconnection and `Last-Event-ID` resume in the browser. SSE was chosen
deliberately under the task's own "prefer the existing architecture" rule.
Polling is not used for events at all.

**4. Linearizable reads.**
`GET /get` is served from the answering node's applied state, so a follower can
return a stale value. Making reads linearizable needs a ReadIndex or lease
mechanism, which is not implemented. Rather than hide this, the response carries
`linearizable: <is this node the leader>` and `lastApplied`, and the KV entries
page carries `servedByLeader`, so the UI can state what it is showing.

**5. Nothing was verified by execution.** See section E.

---

## E. Verification results

**Status: implemented, unverified.** No Go toolchain, no Docker and no network
access exist in the environment this work was done in. The table below maps each
scenario the task asks about to the test that exercises it and the command that
runs it.

Run everything with:

```bash
bash scripts/verify.sh            # macOS/Linux/Git-Bash
powershell -File scripts\verify.ps1   # Windows
```

| Scenario | How it is checked | Where | Result |
|---|---|---|---|
| Normal cluster operation | Exactly one leader elected; every node converges on the same log and state machine | `TestClusterFormsAndServesRealData` → `ElectsExactlyOneLeader`, `ReplicatesToEveryNode` | Not run |
| KV operations | SET/GET/DELETE over real HTTP against the leader; 25 writes + 5 deletes under load with all nodes converging | → `KVOperationsOverHTTP`, `DataStaysConsistentUnderLoad` | Not run |
| Follower failure | Cluster keeps quorum and keeps committing with one follower paused; the leader reports the peer unreachable | `TestFollowerFailureKeepsQuorum` | Not run |
| Node recovery | A restarted node rejoins and catches up to the same state machine | → `RecoveredNodeCatchesUp` | Not run |
| Leader failure | A new leader is elected at a higher term and writes resume | `TestLeaderFailureElectsNewLeader` | Not run |
| Stale leader rejoin | The old leader returns as a follower, not as a second leader | → `OldLeaderRejoinsAsFollower` | Not run |
| Network partition | The isolated minority leader **cannot** commit: a write it accepts is never applied, and no node ever holds the key | `TestMinorityPartitionCannotCommit` | Not run |
| Partition healing | The cluster reconverges on one leader and one log | → `HealingConvergesTheCluster` | Not run |
| Dashboard accuracy | `/api/node`, `/api/raft/log` and `/api/kv/entries` are asserted against the Raft and KV state the node actually holds | → `DashboardAPIsMatchRaftState` | Not run |
| Real-time updates | The SSE stream is read on a background goroutine while the cluster is driven, and must deliver the resulting events | → `EventStreamDeliversLiveUpdates` | Not run |
| Metrics | Counters are scraped before and after activity and must have **increased** — including `kv_operations_total{operation="SET"}` on every node (SET is counted where the entry is applied) and `kv_operations_failed_total{reason="NOT_LEADER"}` | → `MetricsCountersActuallyIncrease` | Not run |
| Error behaviour | A follower refuses writes with `NOT_LEADER`; malformed requests are rejected with typed codes | → `RejectsWritesOnFollowersWithNotLeader`, `RejectsInvalidRequests` | Not run |
| Chaos safety | Without `-enable-chaos`, every `/chaos/*` endpoint is inert (403) | → `ChaosEndpointsAreInertWithoutTheFlag` | Not run |
| Failure-lab controls | Step-down really transfers leadership; pause really removes a node from consensus; resume really rejoins and catches up | `TestChaosControlsDriveTheRealCluster` → `StepDownTransfersLeadership`, `PauseRemovesANodeFromConsensus`, `ResumeRejoinsAndCatchesUp` | Not run |
| Frontend types | `tsc --noEmit` over the whole app | `npm run typecheck` | Not run |
| Frontend build | Production Vite/Nitro build | `npm run build` | Not run |
| Docker config | Compose files parse, service/port/volume/id alignment | `scripts/validate-docker.sh` | Not run |

Still requiring a human, because no automated test can stand in for them:

- `docker compose up --build`, then loading `http://localhost:8080` and watching the dashboard track a real cluster.
- Browser console and backend container logs checked for errors and CORS rejections.
- Prometheus targets up at `http://localhost:9090/targets` and the Grafana dashboard rendering real series.

Every failure message in the integration suite embeds a full dump of what each
node believed at the moment of failure, so a red test says what the cluster
actually thought rather than only which assertion tripped. Paste failing output
back and it can be fixed directly.

---

## F. Run instructions

### Local, three nodes plus dashboard

```bash
# Terminal 1 — cluster (builds ./cmd/node, one data dir per node, chaos on)
bash scripts/start_cluster.sh          # or: powershell -File scripts\start_cluster.ps1

# Terminal 2 — dashboard
npm install
npm run dev                            # http://localhost:3000
```

Node HTTP APIs are on `:8001`, `:8002`, `:8003`; Raft gRPC on `:9001`–`:9003`.
The dashboard's built-in default points at exactly those addresses, so no
configuration is needed for the local path.

To run a single node by hand:

```bash
go build -o raft-node ./cmd/node       # build the PACKAGE, not cmd/node/main.go
./raft-node -id=node1 -http_addr=127.0.0.1:8001 -raft_addr=127.0.0.1:9001 \
            -peers=127.0.0.1:9002,127.0.0.1:9003 -data_dir=data/node1 -enable-chaos
```

Flags, each with an environment-variable fallback: `-id` (`RAFT_NODE_ID`),
`-http_addr` (`RAFT_HTTP_ADDR`), `-raft_addr` (`RAFT_ADDR`), `-advertise_addr`
(`RAFT_ADVERTISE_ADDR`), `-peers` (`RAFT_PEERS`), `-data_dir` (`DATA_DIR`),
`-enable-chaos` (`ENABLE_CHAOS`, default **false**).

Each node needs its **own** `-data_dir`: bbolt takes an exclusive file lock, so
sharing one directory makes the second and third node fail to start.

### Docker

```bash
docker compose up --build
```

- Dashboard — http://localhost:8080
- Node HTTP APIs — http://localhost:8001, :8002, :8003
- Metrics — http://localhost:8001/metrics (and :8002, :8003)

The compose stack enables `ENABLE_CHAOS=true` explicitly, because the Failure
Lab is inert without it. The frontend container reads `RAFT_NODES` at request
time, so to point the same image at a different cluster, change that one
variable — no rebuild.

The addresses in `RAFT_NODES` are the **host-published** ports
(`http://localhost:8001`...), not the compose service names, because the calls
are made by the browser, which resolves names on the host rather than on
`raft-network`.

### Prometheus and Grafana

```bash
docker compose -f docker-compose.yml -f docker-compose-monitoring.yml up --build
```

- Prometheus — http://localhost:9090 (targets: `node1:8000`, `node2:8000`, `node3:8000`)
- Grafana — http://localhost:3001, `admin` / `admin`, with the Prometheus
  datasource and the Raft replication dashboard provisioned automatically.

Grafana is on host port 3001 because the frontend container already uses 3000
internally. Alert rules live in `prometheus-rules.yml`.

### Verification

```bash
bash scripts/verify.sh                 # everything
bash scripts/verify.sh --skip-integration   # fast pass
bash scripts/verify.sh --race          # integration tests under the race detector
```

---

## G. Known issues and manual cleanup

These are real and worth knowing about; none of them are hidden behind a
plausible-looking UI value.

1. **`raft/persistence.go: AppendLogEntry` keys entries by its own counter.**
   It writes `entry_<next_index>` from a `next_index` metadata value instead of
   `entry_<entry.Index>`. At startup the log is restored from those keys
   (`raft/raft.go`), so after a follower truncates conflicting entries the
   persisted keys can drift from the real indices and a restart could restore a
   log that does not match. This is pre-existing, not introduced by this work,
   and was left alone because changing persistence blindly — with no way to run
   the code — risked breaking a working Raft implementation (rule 8). It should
   be fixed, with a test, once the suite is green.

2. **Files that could not be deleted from this environment** (deletion is not
   permitted here — please remove them manually):
   - `grafana-replication-dashboard.json` in the repository root is an orphaned
     duplicate of `grafana-dashboards/raft-replication.json`, which is the one
     Grafana actually mounts.
   - `raft-kv.exe` — a 19.7 MB committed binary. `.gitignore` now excludes build
     output, but this file is already tracked and needs `git rm --cached`.

3. **Stale documentation.** Roughly twenty markdown files in the repository root
   predate this work and describe a different system: bare `1`/`2`/`3` node ids,
   `go run cmd/node/main.go` (which fails with `undefined: newAPI` because the
   package also contains `api.go`), and a backend living in a separate
   repository. Known offenders: `DOCKER.md`, `API_GUIDE.md`,
   `FRONTEND_BACKEND_INTEGRATION.md`, `FRONTEND_INTEGRATION.md`,
   `PERSISTENCE_INTEGRATION.md`, `TESTING.md`, `SNAPSHOTS.md`, `README.md`.
   Anyone following them will be misled. `TESTING.md` in particular should be
   rewritten around `scripts/verify.sh` and the new integration suite.

4. **Chaos is off by default and must stay that way** outside local demos.
   `docker-compose.yml` turns it on deliberately and says so in a comment; a
   production deployment must not.
