# Observability

Inspect Prometheus `http://localhost:9090/targets` and Grafana `http://localhost:3001` → **Raft Log Replication** (UID `raft-replication`). Grafana queries the service `prometheus:9090`. Scrape and rule intervals are 15 s. After recreation allow target discovery, not just HTTP startup. `/health`, Prometheus `up`, and authority to commit are distinct.

`metrics/metrics.go` defines a private registry per node. Labels: `node_id`, fixed peer address, finite state, operation and reason. No request IDs or arbitrary keys. Histograms have buckets, count and sum.

| Exact names | Type | Measurement site / time | Grafana panel |
|---|---|---|---|
| `raft_current_term`, `raft_commit_index`, `raft_last_applied_index`, `raft_last_included_index` | gauges | cmd/node, current consensus snapshot on scrape | None |
| `raft_log_size` | gauge | Absolute last log index, not retained bytes or length | Last Log Index per Node |
| `raft_state`, `raft_leader_id` | gauges | One-hot local role and 0/1 leadership flag (despite the name); transitions + scrape | Leadership filters lag |
| `raft_replication_lag` | gauge | Leader's last index minus peer match index | Replication Lag per Peer |
| `raft_log_entries_replicated_total` | counter | Acknowledged peer match advancement on append with entries, raft/log.go | Log Replication Rate, not client throughput |
| `raft_elections_total`, `raft_term_changes_total`, `raft_leader_changes_total` | counters | Campaign, term change, locally known leader change (including loss) | None |
| `raft_election_duration_seconds` | histogram | Winning elections only | None |
| `raft_append_entries_total`, `raft_append_entries_failed_total`, `raft_append_entries_latency_seconds` | counters, histogram | Outgoing append/heartbeat attempts, transport failures and RTT. Log rejection is an RPC response. | RPC Latency p95 |
| `raft_request_vote_total`, `raft_request_vote_failed_total`, `raft_request_vote_latency_seconds` | counters, histogram | Outgoing vote attempts; rejection is not transport failure | None |
| `raft_install_snapshot_total` | counter | Outbound install attempts | None |
| `raft_snapshots_generated_total`, `raft_snapshot_size_bytes`, `raft_snapshot_duration_seconds` | counter, histograms | Completed local snapshots, serialized bytes, duration | None |
| `raft_snapshots_installed_total`, `raft_log_entries_truncated_total` | counters | Completed remote installations; local compaction/conflict removals | None |
| `kv_store_keys` | gauge | KV map cardinality | None |
| `kv_operations_total`, `kv_operation_latency_seconds` | counter, histogram | Store calls including application on replicas/replay. Not HTTP request counts or end-to-end latency. | None |
| `kv_operations_failed_total` | counter | Instrumented rejected API operations; not all possible HTTP/storage errors | None |

Start with `up{job="raft-cluster"}`, then compare roles/terms, leader-only per-peer lag, append failures, and commit vs applied. Idle clusters legitimately have zero write rate. Compare sample timestamps after a failure: old role or lag series cannot confer authority. Grafana filters lag to observed leaders; alerts no longer call an idle cluster stalled. No OS CPU/network bandwidth metrics are synthesized. End-to-end browser receipt timings are separate from store latency histograms.
