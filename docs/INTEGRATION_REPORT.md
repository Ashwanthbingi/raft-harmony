# Frontend/backend integration — 26 November 2026

The working tree already contained real API probes, SSE and failure controls; earlier mock-dashboard findings are historical, not the state this audit started from. The [previous report](history/INTEGRATION_REPORT.previous.md) is preserved. Current acceptance and exceptions: [engineering report](ENGINEERING_REPORT.md).

| Surface | React component → hook/client | Endpoint → runtime source | Verification and limitations |
|---|---|---|---|
| Landing, links, topology | index, SiteNav, ClusterViz → ClusterProvider/useCluster | `/api/node` → roles, addresses and peer contact | Trigonometry is placement, not simulated telemetry. Navigation changes routes. |
| Dashboard, node drawer, roles/term/health/quorum, commit/applied | dashboard, ClusterStatusView → probeCluster | `/api/node` → Raft.Status, healthFrom, KV stats, Go runtime, bbolt file size | Compared HTTP to in-process state; Chrome displayed a live leader and three nodes. Reachability is not read authority. |
| Replication, timeline, log explorer | dashboard/ClusterViz/useRaftLog | `/api/node` peer next/match/lag/RTT, `/api/raft/log` retained entries | Heartbeat animation illustrates cadence, not a packet capture. |
| Performance cards and charts | dashboard/telemetry → useSeries | sampled counters, mean latency and Raft lag | No invented CPU, disk or bandwidth. Rates require two observations, and missing values are unavailable. |
| Events, connection indicator, Clear | useClusterEvents → EventSource per node | `/api/events/stream`, `/api/events` → bounded Raft event ring | Live SSE integration test; browser reconnect, 15 s keepalives, cleanup. Clear is local. No global ordering or durable event history. |
| Set/delete/get, node selector, receipts | KVOperations → API client | `/set`, `/delete` → propose/commit/apply; `/get` local store; `/api/node` recent operations | Chrome submitted and read real keys on the container deployment and on the final native binaries with the clean production bundle. Local reads can be stale even on a leader. No replay on ambiguous write failure. |
| Stored keys, node and page selectors | operations → useKvEntries | `/api/kv/entries` → actual sorted local store page | No previous-node/page placeholder. |
| Pause, resume, partition, heal, step-down | FailureLab → chaos client | `/chaos/*` → real Raft traffic and election controls | Integration tests cover failures/disabled controls; not a process restart. Live membership removed. |
| Snapshot, refresh, sidebar, filters | FailureLab/dashboard handlers | `/api/snapshot` → durable image; refresh refetches probes; sidebar and filters operate on local view | Snapshot tested; not every control has a separate browser assertion. |
| Runtime layout | cluster-config server function → ClusterProvider | `RAFT_NODES` list of browser-visible endpoints | Invalid explicit config no longer silently becomes local defaults. Leader resolution uses roles/terms. |

SSE fits one-way events; commands have individual HTTP responses. A slow or disconnected subscriber can miss history and restarts reset sequences. Node observations are sampled separately. A stale leader can still claim leadership: a strong read or successful quorum commit, not a dashboard badge, establishes authority. Explorer data intentionally includes keys and values; use trusted demo data only.
